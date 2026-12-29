package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// Reports, lost items, blocks and disclosures (SAF-FR-07..09, SAF-BR-11/14/15; slice T4, TSD §13.8).

// BlockCache is blk:{rider_id} (§3): the rider's blocked drivers.
type BlockCache interface {
	// Get returns the cached list; ok false on a miss.
	Get(ctx context.Context, riderID string) (ids []string, ok bool)
	Set(ctx context.Context, riderID string, ids []string)
	Drop(ctx context.Context, riderID string)
}

func (s *Service) dropBlocks(ctx context.Context, riderID string) {
	if s.Blocks != nil {
		s.Blocks.Drop(ctx, riderID)
	}
}

func text(t string, maxRunes int) error {
	if t == "" || utf8.RuneCountInString(t) > maxRunes {
		return apperr.New(apperr.Invalid, "", "the text is 1 to 4000 characters")
	}
	return nil
}

// endedTrip reads a trip the user rode or drove that has ended within SAF-P-09; role is
// RIDER or DRIVER.
func (s *Service) endedTrip(ctx context.Context, tripID, userID string, riderOnly bool) (Trip, string, error) {
	missing := notFound(domain.ReasonTripNotFound, "trip not found")
	if !isUUID(tripID) || !isUUID(userID) {
		return Trip{}, "", missing
	}
	t, err := s.Trips.Get(ctx, tripID)
	if err != nil {
		return Trip{}, "", err
	}
	role := ""
	switch userID {
	case t.RiderID:
		role = "RIDER"
	case t.DriverID:
		role = "DRIVER"
	}
	if role == "" || (riderOnly && role != "RIDER") {
		return Trip{}, "", missing
	}
	if t.Ended.IsZero() {
		return Trip{}, "", apperr.New(apperr.FailedPrecondition, domain.ReasonReportTooEarly,
			"the trip has not ended; use SOS during a trip")
	}
	if s.now().Sub(t.Ended) > s.params().ReportWindow {
		return Trip{}, "", apperr.New(apperr.FailedPrecondition, domain.ReasonReportClosed,
			"reports are taken within SAF-P-09 of the trip")
	}
	return t, role, nil
}

// ReportIssue takes a safety report (SAF-FR-07, SAF-BR-14): a case at the category's
// priority; a second report by the same person adds to it and may raise its priority; a P2
// report by the rider suspends the driver pending review (SAF-BR-10).
func (s *Service) ReportIssue(ctx context.Context, tripID, userID, category, body string) (store.Case, error) {
	prio, ok := domain.ReportPriority(category)
	if !ok {
		return store.Case{}, apperr.New(apperr.Invalid, "", "unknown report category")
	}
	body = strings.TrimSpace(body)
	if body != "" { // words are optional (SAF-BR-21)
		if err := text(body, 4000); err != nil {
			return store.Case{}, err
		}
	}
	t, role, err := s.endedTrip(ctx, tripID, userID, false)
	if err != nil {
		return store.Case{}, err
	}
	p, now := s.params(), s.now()
	var c store.Case
	page := false
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		hold := prio == 2 && role == "RIDER" && t.DriverID != ""
		r, err := store.GetReport(ctx, tx, tripID, userID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			ack, resolve := p.Due(prio, now)
			c = store.Case{ID: uuid.NewString(), Kind: domain.KindSafetyReport, Priority: prio, State: domain.Open,
				TripID: tripID, RiderID: t.RiderID, DriverID: t.DriverID, AckBy: ack, ResolveBy: resolve, Opened: now,
				ParamsVersion: p.Ref}
			if c, _, err = store.InsertCase(ctx, tx, c); err != nil {
				return err
			}
			if added, err := store.InsertReport(ctx, tx, store.Report{TripID: tripID, ReporterID: userID, Role: role,
				Category: category, CaseID: c.ID, Created: now}); err != nil || !added {
				if err == nil {
					err = apperr.New(apperr.Unavailable, "", "a report on this trip was just made; retry")
				}
				return err
			}
			for _, e := range []store.Event{{Type: "OPENED", Actor: role, Text: "SAFETY_REPORT " + category, At: now},
				{Type: "REPORT_TEXT", Actor: role, Text: body, At: now}} {
				if e.Text == "" {
					continue
				}
				if err := store.AppendEvent(ctx, tx, c.ID, e); err != nil {
					return err
				}
			}
			if err := store.AddTask(ctx, tx, c.ID, domain.PhaseOpen, 0, now); err != nil { // evidence (§5.7)
				return err
			}
			if err := outbox.Write(ctx, tx, caseMsg(c.ID, opened(c))); err != nil {
				return err
			}
			page = prio <= 2
		case err != nil:
			return err
		default:
			if c, err = store.GetCase(ctx, tx, r.CaseID, true); err != nil {
				return err
			}
			if c.State == domain.Resolved {
				return apperr.New(apperr.FailedPrecondition, domain.ReasonCaseResolved, "the report's case is closed")
			}
			if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "REPORT_TEXT", Actor: role,
				Text: strings.TrimSuffix(category+": "+body, ": "), At: now}); err != nil {
				return err
			}
			if prio >= c.Priority {
				hold = false // no more serious than before: nothing changes
				break
			}
			c.Priority = prio
			c.AckBy, c.ResolveBy = p.Due(prio, c.Opened)
			if err := store.Reprioritize(ctx, tx, c); err != nil {
				return err
			}
			if err := store.SetReportCategory(ctx, tx, tripID, userID, category); err != nil {
				return err
			}
			if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "PRIORITY_RAISED", Actor: role,
				Text: category, At: now}); err != nil {
				return err
			}
			page = prio <= 2
		}
		if hold {
			return s.raiseFlag(ctx, tx, c, domain.FlagReportPending, domain.FlagReportPending, "trust-safety", now)
		}
		return nil
	})
	if err != nil {
		return store.Case{}, err
	}
	if page {
		s.pageCase(ctx, c)
	}
	slog.InfoContext(ctx, "safety report", obs.TripID(tripID), "case_id", c.ID, "priority", c.Priority)
	return c, nil
}

// ReportLostItem opens (or adds to) the trip's P4 LOST_ITEM case (SAF-FR-09, SAF-BR-15).
func (s *Service) ReportLostItem(ctx context.Context, tripID, riderID, description string) (store.Case, error) {
	if err := text(description, 4000); err != nil {
		return store.Case{}, err
	}
	t, _, err := s.endedTrip(ctx, tripID, riderID, true)
	if err != nil {
		return store.Case{}, err
	}
	p, now := s.params(), s.now()
	ack, resolve := p.Due(4, now)
	c := store.Case{ID: uuid.NewString(), Kind: domain.KindLostItem, Priority: 4, State: domain.Open, TripID: tripID,
		RiderID: t.RiderID, DriverID: t.DriverID, AckBy: ack, ResolveBy: resolve, Opened: now, ParamsVersion: p.Ref}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var created bool
		var err error
		if c, created, err = store.InsertCase(ctx, tx, c); err != nil {
			return err
		}
		if !created {
			if _, err := store.GetCase(ctx, tx, c.ID, true); err != nil {
				return err
			}
			return store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "REPORT_TEXT", Actor: "RIDER", Text: description, At: now})
		}
		for _, e := range []store.Event{{Type: "OPENED", Actor: "RIDER", Text: "LOST_ITEM", At: now},
			{Type: "REPORT_TEXT", Actor: "RIDER", Text: description, At: now}} {
			if err := store.AppendEvent(ctx, tx, c.ID, e); err != nil {
				return err
			}
		}
		return outbox.Write(ctx, tx, caseMsg(c.ID, opened(c)))
	})
	return c, err
}

// reviewNonReturns opens the driver's P3 QUALITY_REVIEW case once SAF-P-10 is reached
// (SAF-BR-15); in the transaction that closed a lost item NOT_RETURNED.
func (s *Service) reviewNonReturns(ctx context.Context, tx pgx.Tx, driverID string, now time.Time) error {
	p := s.params()
	n, err := store.NotReturned(ctx, tx, driverID, now.Add(-p.LostWindow))
	if err != nil || n < p.LostNotReturned {
		return err
	}
	ack, resolve := p.Due(3, now)
	c, created, err := store.InsertCase(ctx, tx, store.Case{ID: uuid.NewString(), Kind: domain.KindQuality, Priority: 3,
		State: domain.Open, DriverID: driverID, AckBy: ack, ResolveBy: resolve, Opened: now, ParamsVersion: p.Ref})
	if err != nil || !created {
		return err
	}
	if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "OPENED", Actor: "trust-safety",
		Text: "lost items not returned (SAF-BR-15)", At: now}); err != nil {
		return err
	}
	return outbox.Write(ctx, tx, caseMsg(c.ID, opened(c)))
}

// BlockDriver is the trip's rider blocking its driver from trip history (SAF-FR-08).
func (s *Service) BlockDriver(ctx context.Context, tripID, riderID string) error {
	missing := notFound(domain.ReasonTripNotFound, "trip not found")
	if !isUUID(tripID) || !isUUID(riderID) {
		return missing
	}
	t, err := s.Trips.Get(ctx, tripID)
	if err != nil {
		return err
	}
	if t.RiderID != riderID || t.DriverID == "" {
		return missing
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		_, err := store.AddBlock(ctx, tx, riderID, t.DriverID, domain.BlockRider, "", s.now())
		return err
	})
	if err == nil {
		s.dropBlocks(ctx, riderID)
	}
	return err
}

// GetBlocks are the drivers never to be matched with the rider (DSP-BR-06), for dispatch.
func (s *Service) GetBlocks(ctx context.Context, riderID string) ([]string, error) {
	if !isUUID(riderID) {
		return nil, nil
	}
	if s.Blocks != nil {
		if ids, ok := s.Blocks.Get(ctx, riderID); ok {
			return ids, nil
		}
	}
	ids, err := store.Blocks(ctx, s.Store.Pool, riderID)
	if err == nil && s.Blocks != nil {
		s.Blocks.Set(ctx, riderID, ids)
	}
	return ids, err
}

// RecordDataRequest logs an authority's data request, approved by the lead recording it
// (SAF-BR-11/12).
func (s *Service) RecordDataRequest(ctx context.Context, authority, reference, scope, caseID, note string) (store.DataRequest, error) {
	st, err := caller(ctx)
	if err != nil {
		return store.DataRequest{}, err
	}
	if !st.lead {
		return store.DataRequest{}, leadOnly("approving a disclosure")
	}
	if authority == "" || reference == "" || scope == "" || len(scope) > 4000 || len(note) > 4000 {
		return store.DataRequest{}, apperr.New(apperr.Invalid, "", "authority, reference and scope (up to 4000 characters) are required")
	}
	if caseID != "" && !isUUID(caseID) {
		return store.DataRequest{}, notFound(domain.ReasonCaseNotFound, "case not found")
	}
	now := s.now()
	d := store.DataRequest{ID: uuid.NewString(), Authority: authority, Reference: reference, Scope: scope, CaseID: caseID,
		Note: note, ApprovedBy: st.id, Created: now}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if caseID != "" {
			if _, err := store.GetCase(ctx, tx, caseID, true); errors.Is(err, store.ErrNotFound) {
				return notFound(domain.ReasonCaseNotFound, "case not found")
			} else if err != nil {
				return err
			}
			if err := store.AppendEvent(ctx, tx, caseID, store.Event{Type: "DATA_REQUEST", Actor: st.id,
				Text: authority + " " + reference, At: now}); err != nil {
				return err
			}
		}
		return store.InsertDataRequest(ctx, tx, d)
	})
	return d, err
}

// MarkDisclosed records that the data went out (lead-only, once).
func (s *Service) MarkDisclosed(ctx context.Context, id string) (store.DataRequest, error) {
	st, err := caller(ctx)
	if err != nil {
		return store.DataRequest{}, err
	}
	if !st.lead {
		return store.DataRequest{}, leadOnly("recording a disclosure")
	}
	missing := notFound(domain.ReasonDataReqMissing, "data request not found")
	if !isUUID(id) {
		return store.DataRequest{}, missing
	}
	now := s.now()
	var d store.DataRequest
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		if d, err = store.GetDataRequest(ctx, tx, id); errors.Is(err, store.ErrNotFound) {
			return missing
		} else if err != nil || d.Disclosed != nil {
			return err
		}
		d.Disclosed = &now
		if d.CaseID != "" {
			if _, err := store.GetCase(ctx, tx, d.CaseID, true); err == nil {
				if err := store.AppendEvent(ctx, tx, d.CaseID, store.Event{Type: "DATA_DISCLOSED", Actor: st.id,
					Text: d.Authority + " " + d.Reference, At: now}); err != nil {
					return err
				}
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		return store.SetDisclosed(ctx, tx, id, now)
	})
	return d, err
}

// DataRequests are the disclosure log, newest first (lead-only).
func (s *Service) DataRequests(ctx context.Context) ([]store.DataRequest, error) {
	st, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	if !st.lead {
		return nil, leadOnly("reading the disclosure log")
	}
	return store.DataRequests(ctx, s.Store.Pool, 200)
}
