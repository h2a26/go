package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// Evidence, the retention purge and legal holds (TSD §5.7, SAF-BR-13; slice T2 in §13.4).

// Sources read evidence from its owners as JSON. A trip that trip does not know is an
// apperr NotFound; anything else is retried.
type Sources interface {
	Trip(ctx context.Context, tripID string) ([]byte, error)
	// Trace waits briefly for finalSeq when it is not 0.
	Trace(ctx context.Context, tripID string, finalSeq uint64) ([]byte, error)
}

// Objects keep evidence content: S3 under the trust-safety KMS key in AWS. Delete of a
// missing object succeeds.
type Objects interface {
	Put(ctx context.Context, key string, b []byte) error
	Get(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error
}

var (
	missingG, _ = meter.Int64Gauge("rh_safety_evidence_missing",
		metric.WithDescription("Evidence captures not done an hour after they were scheduled"))
	holdsDueG, _ = meter.Int64Gauge("rh_safety_legal_holds_review_due",
		metric.WithDescription("Active legal holds past their review date"))
	purgedN, _ = meter.Int64Counter("rh_safety_cases_purged_total",
		metric.WithDescription("Cases whose evidence and personal fields were purged"))
)

const (
	taskBatch   = 20
	maxBackoff  = 10 * time.Minute
	firstBackof = 10 * time.Second
)

func objectKey(caseID, phase, source string) string {
	return "case/" + caseID + "/" + phase + "/" + source
}

// CaptureDue runs the due evidence captures (job ts-evidence, one pod). A capture that fails
// is retried later with backoff; it never gives up.
func (s *Service) CaptureDue(ctx context.Context) (int, error) {
	tasks, err := store.DueTasks(ctx, s.Store.Pool, s.now(), taskBatch)
	if err != nil {
		return 0, err
	}
	done := 0
	for _, t := range tasks {
		if err := s.capture(ctx, t); err != nil {
			wait := min(firstBackof<<min(t.Attempts, 10), maxBackoff)
			slog.WarnContext(ctx, "evidence capture failed; retrying", "case_id", t.CaseID, "phase", t.Phase,
				"attempts", t.Attempts+1, obs.Err(err))
			if err := store.RetryTask(ctx, s.Store.Pool, t, s.now().Add(wait)); err != nil {
				return done, err
			}
			continue
		}
		done++
	}
	return done, nil
}

type captured struct {
	source string
	body   []byte
}

func (s *Service) capture(ctx context.Context, t store.Task) error {
	c, err := store.GetCase(ctx, s.Store.Pool, t.CaseID, false)
	if errors.Is(err, store.ErrNotFound) {
		return store.DoneTask(ctx, s.Store.Pool, t)
	} else if err != nil {
		return err
	}
	if c.Purged != nil || c.TripID == "" {
		return store.DoneTask(ctx, s.Store.Pool, t)
	}
	trip, err := s.Sources.Trip(ctx, c.TripID)
	if apperr.KindOf(err) == apperr.NotFound {
		return s.finish(ctx, t, nil, "trip not known to trip")
	} else if err != nil {
		return err
	}
	trace, err := s.Sources.Trace(ctx, c.TripID, t.FinalSeq)
	if err != nil {
		return err
	}
	got := []captured{{domain.SourceTrip, trip}, {domain.SourceTrace, trace}}
	for _, g := range got {
		if err := s.Objects.Put(ctx, objectKey(c.ID, t.Phase, g.source), g.body); err != nil {
			return err
		}
	}
	return s.finish(ctx, t, got, "")
}

// finish records the captured items (or why there are none) and ends the task, in one
// transaction on the locked case.
func (s *Service) finish(ctx context.Context, t store.Task, got []captured, unavailable string) error {
	now := s.now()
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		c, err := store.GetCase(ctx, tx, t.CaseID, true)
		if err != nil {
			return err
		}
		if c.Purged == nil {
			if unavailable != "" {
				if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "EVIDENCE_UNAVAILABLE", Actor: "trust-safety",
					Text: t.Phase + ": " + unavailable, At: now}); err != nil {
					return err
				}
			}
			for _, g := range got {
				sum := sha256.Sum256(g.body)
				added, err := store.AddItem(ctx, tx, c.ID, store.Item{Source: g.source, Phase: t.Phase,
					ObjectKey: objectKey(c.ID, t.Phase, g.source), SHA256: sum[:], Size: int64(len(g.body)), Captured: now})
				if err != nil {
					return err
				}
				if added {
					if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "EVIDENCE_CAPTURED", Actor: "trust-safety",
						Text: g.source + " " + t.Phase, At: now}); err != nil {
						return err
					}
				}
			}
		}
		return store.DoneTask(ctx, tx, t)
	})
}

// EvidenceItem is one piece of evidence with its content.
type EvidenceItem struct {
	store.Item
	Content []byte
}

// SHA256Hex is the item's hash as hex.
func (e EvidenceItem) SHA256Hex() string { return hex.EncodeToString(e.SHA256) }

// Evidence reads a case's evidence for a safety agent or lead and records the read in the
// timeline (SAF-BR-13: every evidence read is accountable).
func (s *Service) Evidence(ctx context.Context, caseID string) ([]EvidenceItem, *time.Time, error) {
	var out []EvidenceItem
	var purged *time.Time
	_, err := s.change(ctx, caseID, func(tx pgx.Tx, c *store.Case, _ staff, _ time.Time) (store.Event, error) {
		if c.Purged != nil {
			purged = c.Purged
			return store.Event{Type: "EVIDENCE_READ", Text: "purged"}, nil
		}
		items, err := store.Items(ctx, tx, c.ID)
		if err != nil {
			return store.Event{}, err
		}
		for _, it := range items {
			b, err := s.Objects.Get(ctx, it.ObjectKey)
			if err != nil {
				return store.Event{}, err
			}
			out = append(out, EvidenceItem{Item: it, Content: b})
		}
		return store.Event{Type: "EVIDENCE_READ"}, nil
	})
	return out, purged, err
}

// PurgeDue purges resolved cases past purge_after without an active legal hold (job
// ts-retention, one pod). Each case is purged on its locked row, so a hold placed meanwhile
// wins; objects go before rows so a failure leaves nothing unreferenced behind.
func (s *Service) PurgeDue(ctx context.Context) (int, error) {
	n := 0
	for {
		ids, err := store.PurgeDue(ctx, s.Store.Pool, s.now(), 200)
		if err != nil || len(ids) == 0 {
			return n, err
		}
		for _, id := range ids {
			if err := s.purge(ctx, id); err != nil {
				return n, err
			}
			n++
			purgedN.Add(ctx, 1)
		}
	}
}

func (s *Service) purge(ctx context.Context, caseID string) error {
	now := s.now()
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		c, err := store.GetCase(ctx, tx, caseID, true)
		if err != nil {
			return err
		}
		if c.Purged != nil || c.LegalHold || c.PurgeAfter == nil || !c.PurgeAfter.Before(now) {
			return nil
		}
		items, err := store.Items(ctx, tx, c.ID)
		if err != nil {
			return err
		}
		for _, it := range items {
			if err := s.Objects.Delete(ctx, it.ObjectKey); err != nil {
				return err
			}
		}
		return store.Purge(ctx, tx, c.ID, now)
	})
}

// RecordGauges sets the evidence and legal-hold gauges (from the ts-sla job).
func (s *Service) RecordGauges(ctx context.Context) error {
	now := s.now()
	missing, err := store.StaleTasks(ctx, s.Store.Pool, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	due, err := store.HoldsDue(ctx, s.Store.Pool, now)
	if err != nil {
		return err
	}
	missingG.Record(ctx, missing)
	holdsDueG.Record(ctx, due)
	return nil
}

// PlaceHold puts a legal hold on a case; safety lead only (SAF-BR-13).
func (s *Service) PlaceHold(ctx context.Context, caseID, reason, authorityRef string) (store.Hold, error) {
	if reason == "" {
		return store.Hold{}, apperr.New(apperr.Invalid, "", "a reason is required")
	}
	var h store.Hold
	_, err := s.change(ctx, caseID, func(tx pgx.Tx, c *store.Case, st staff, now time.Time) (store.Event, error) {
		if !st.lead {
			return store.Event{}, leadOnly("a legal hold")
		}
		if c.Purged != nil {
			return store.Event{}, apperr.New(apperr.FailedPrecondition, domain.ReasonCasePurged, "the case is already purged")
		}
		h = store.Hold{ID: uuid.NewString(), CaseID: c.ID, Reason: reason, AuthorityRef: authorityRef, PlacedBy: st.id,
			Placed: now, ReviewBy: now.Add(s.params().HoldReview)}
		c.LegalHold = true
		return store.Event{Type: "HOLD_PLACED", Text: reason}, store.InsertHold(ctx, tx, h)
	})
	return h, err
}

// RenewHold is a hold's review: it stays, due again after SAF-P-08.
func (s *Service) RenewHold(ctx context.Context, holdID, note string) (store.Hold, error) {
	return s.changeHold(ctx, holdID, func(h *store.Hold, now time.Time) store.Event {
		h.ReviewBy = now.Add(s.params().HoldReview)
		return store.Event{Type: "HOLD_RENEWED", Text: note}
	})
}

// LiftHold lifts a hold; with no other hold, a resolved case past purge_after goes at the
// next ts-retention run.
func (s *Service) LiftHold(ctx context.Context, holdID, reason string) (store.Hold, error) {
	if reason == "" {
		return store.Hold{}, apperr.New(apperr.Invalid, "", "a reason is required")
	}
	return s.changeHold(ctx, holdID, func(h *store.Hold, now time.Time) store.Event {
		h.Lifted = &now
		return store.Event{Type: "HOLD_LIFTED", Text: reason}
	})
}

func (s *Service) changeHold(ctx context.Context, holdID string, fn func(h *store.Hold, now time.Time) store.Event) (store.Hold, error) {
	if !isUUID(holdID) {
		return store.Hold{}, notFound(domain.ReasonHoldNotFound, "legal hold not found")
	}
	h, err := store.GetHold(ctx, s.Store.Pool, holdID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Hold{}, notFound(domain.ReasonHoldNotFound, "legal hold not found")
	} else if err != nil {
		return store.Hold{}, err
	}
	_, err = s.change(ctx, h.CaseID, func(tx pgx.Tx, _ *store.Case, st staff, now time.Time) (store.Event, error) {
		if !st.lead {
			return store.Event{}, leadOnly("a legal hold")
		}
		if h, err = store.GetHold(ctx, tx, holdID); err != nil {
			return store.Event{}, err
		}
		if h.Lifted != nil {
			return store.Event{}, apperr.New(apperr.FailedPrecondition, domain.ReasonHoldLifted, "the hold is lifted")
		}
		e := fn(&h, now)
		if h.Lifted != nil {
			h.LiftedBy = st.id
		}
		return e, store.SaveHold(ctx, tx, h)
	})
	return h, err
}

// Holds lists legal holds for a safety lead.
func (s *Service) Holds(ctx context.Context, reviewDue bool, caseID string) ([]store.Hold, error) {
	st, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	if !st.lead {
		return nil, leadOnly("the legal holds")
	}
	if caseID != "" && !isUUID(caseID) {
		return nil, apperr.New(apperr.Invalid, "", "case_id must be a UUID")
	}
	return store.ListHolds(ctx, s.Store.Pool, caseID, reviewDue, s.now())
}
