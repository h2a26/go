// Package app is trust-safety's use cases (trust-safety TSD §5, slice T1 in §13.2): SOS, share
// links, risk checks and the safety case queue worked by first-line agents and the safety
// lead (SAF-BR-12).
package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// TopicCases is safety.case.lifecycle.v1 (TSD §4).
const TopicCases = "safety.case.lifecycle.v1"

// Trip is what trust-safety needs of a trip.
type Trip struct {
	RiderID, DriverID, State string
	// Ended is when it completed or was cancelled; zero while it is live.
	Ended time.Time
	// Dropoff is the destination the rider asked for.
	Dropoff *geo.Point
}

// ErrTripUnavailable is trip not answering (RaiseSos still opens the case, TSD §13.2).
var ErrTripUnavailable = errors.New("trip unavailable")

// Trips is the trip service; NotFound is an apperr NotFound, unavailability ErrTripUnavailable.
type Trips interface {
	Get(ctx context.Context, tripID string) (Trip, error)
	// Arrival is when the driver reaches the pickup or the destination, zero when not known.
	Arrival(ctx context.Context, tripID, riderID string) (time.Time, error)
}

// Pager pages people about a case: only the case ID and priority leave the service.
type Pager interface {
	Page(ctx context.Context, target, caseID string, priority int)
}

// Page targets (TSD §5.6).
const (
	PageOnCall     = "on_call"
	PageLead       = "safety_lead"
	PageIncident   = "incident"
	PageSupervisor = "supervisor"
)

// Service is trust-safety.
type Service struct {
	Store store.Store
	Trips Trips
	Pager Pager
	// Sources and Objects hold the evidence copied into cases (§5.7, slice T2).
	Routes Routes
	// Blocks caches GetBlocks per rider (blk:, §13.8); nil reads the table every time.
	Blocks   BlockCache
	Sources  Sources
	Objects  Objects
	Clock    clock.Clock
	ParamSet *params.Set[domain.Params]
	Params   domain.Params // when ParamSet is nil (tests)
	// RuleSet is the four-eyes risk rule set (§13.10); Rules when it is nil (tests).
	RuleSet *params.Set[domain.RiskRules]
	Rules   domain.RiskRules

	arrivals arrivals
}

var (
	meter   = otel.Meter("github.com/h2a26/go/services/trust-safety")
	sosN, _ = meter.Int64Counter("rh_safety_sos_total", metric.WithDescription("SOS raised"))
	ackS, _ = meter.Float64Histogram("rh_safety_sos_ack_seconds", metric.WithDescription("Time from SOS to acknowledgement"),
		metric.WithUnit("s"))
	breachN, _ = meter.Int64Counter("rh_safety_sla_breaches_total",
		metric.WithDescription("Cases not acknowledged within their target"))
)

func (s *Service) params() domain.Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}

func (s *Service) now() time.Time { return s.Clock.Now().UTC() }

func notFound(reason, msg string) error { return apperr.New(apperr.NotFound, reason, msg) }

func caseMsg(caseID string, m proto.Message) outbox.Message {
	return outbox.Message{Topic: TopicCases, Key: caseID, Payload: m}
}

// RaiseSos opens the P1 case (SAF-FR-03, SAF-BR-08/10) and gives the reporter a share link.
// A second SOS on the trip returns the open case with a fresh link.
func (s *Service) RaiseSos(ctx context.Context, tripID, userID, role string, point *commonv1.LatLng) (store.Case, Link, error) {
	if uuid.Validate(tripID) != nil || uuid.Validate(userID) != nil || (role != "RIDER" && role != "DRIVER") {
		return store.Case{}, Link{}, apperr.New(apperr.Invalid, "", "trip_id, user_id and role RIDER or DRIVER are required")
	}
	lctx, cancel := context.WithTimeout(ctx, time.Second)
	t, err := s.Trips.Get(lctx, tripID)
	cancel()
	lookupFailed := false
	switch {
	case errors.Is(err, ErrTripUnavailable):
		lookupFailed = true
	case err != nil:
		return store.Case{}, Link{}, err
	case (role == "RIDER" && t.RiderID != userID) || (role == "DRIVER" && t.DriverID != userID):
		return store.Case{}, Link{}, notFound(domain.ReasonTripNotFound, "trip not found")
	}
	p, now := s.params(), s.now()
	ack, resolve := p.Due(1, now)
	c := store.Case{ID: uuid.NewString(), Kind: domain.KindSOS, Priority: 1, State: domain.Open, TripID: tripID,
		RiderID: t.RiderID, DriverID: t.DriverID, AckBy: ack, ResolveBy: resolve, Opened: now, ParamsVersion: p.Ref}
	if lookupFailed && role == "RIDER" {
		c.RiderID = userID
	} else if lookupFailed {
		c.DriverID = userID
	}
	var link Link
	created := false
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		if c, created, err = store.InsertCase(ctx, tx, c); err != nil {
			return err
		}
		// A link already sent to family keeps working (SAF-BR-17).
		live, err := store.HasLiveLink(ctx, tx, tripID, userID, now)
		if err != nil {
			return err
		}
		if !live {
			if link, err = newLink(ctx, tx, tripID, userID, now); err != nil {
				return err
			}
		}
		if !created {
			if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "SOS_REPEATED", Actor: role, At: now}); err != nil {
				return err
			}
			return s.riderSOS(ctx, tx, c, role, now)
		}
		if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "OPENED", Actor: role, Text: "SOS", At: now}); err != nil {
			return err
		}
		if err := store.AddTask(ctx, tx, c.ID, domain.PhaseOpen, 0, now); err != nil { // evidence (§5.7)
			return err
		}
		if lookupFailed {
			if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "TRIP_LOOKUP_FAILED", Actor: "trust-safety",
				Text: "driver not known yet; suspend with an action if needed", At: now}); err != nil {
				return err
			}
		}
		for _, m := range []outbox.Message{
			caseMsg(c.ID, &safetyv1.SosRaised{CaseId: c.ID, TripId: tripID, UserId: userID, Role: role, Point: point, AtMs: now.UnixMilli()}),
			caseMsg(c.ID, opened(c)),
		} {
			if err := outbox.Write(ctx, tx, m); err != nil {
				return err
			}
		}
		return s.riderSOS(ctx, tx, c, role, now)
	})
	if err != nil {
		return store.Case{}, Link{}, err
	}
	if created {
		sosN.Add(ctx, 1, metric.WithAttributes(attribute.String("role", role)))
		s.Pager.Page(ctx, PageOnCall, c.ID, 1)
		s.Pager.Page(ctx, PageLead, c.ID, 1) // every P1 reaches the lead at once (SAF-BR-12)
		slog.InfoContext(ctx, "sos raised", obs.TripID(tripID), "case_id", c.ID, "role", role)
	}
	return c, link, nil
}

// riderSOS suspends the driver of a rider's SOS: it is an allegation until it is
// classified (SAF-BR-10), also when the driver had asked for help on the trip first. Once
// per case: a rider who taps again does not undo what an agent decided since.
func (s *Service) riderSOS(ctx context.Context, tx pgx.Tx, c store.Case, role string, now time.Time) error {
	if role != "RIDER" || c.DriverID == "" {
		return nil
	}
	flags, err := store.CaseFlags(ctx, tx, c.ID)
	if err != nil {
		return err
	}
	for _, f := range flags {
		if f.Flag == domain.FlagSOSPending {
			return nil
		}
	}
	return s.raiseFlag(ctx, tx, c, domain.FlagSOSPending, domain.FlagSOSPending, "trust-safety", now)
}

func opened(c store.Case) *safetyv1.CaseOpened {
	return &safetyv1.CaseOpened{CaseId: c.ID, Kind: c.Kind, Priority: int32(c.Priority), TripId: c.TripID, //nolint:gosec // 1..4
		SubjectRiderId: c.RiderID, SubjectDriverId: c.DriverID, SlaAckByMs: c.AckBy.UnixMilli(), AtMs: c.Opened.UnixMilli(),
		ParamsVersion: c.ParamsVersion}
}

func (s *Service) raiseFlag(ctx context.Context, tx pgx.Tx, c store.Case, flag, reason, actor string, now time.Time) error {
	f := store.Flag{ID: uuid.NewString(), SubjectType: domain.SubjectDriver, SubjectID: c.DriverID, Flag: flag,
		Source: c.Kind, CaseID: c.ID, Action: domain.ActionSuspendDriver, Reason: reason, Actor: actor, Created: now}
	if err := store.InsertFlag(ctx, tx, f); err != nil {
		return err
	}
	if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "FLAG_RAISED", Actor: actor,
		Text: f.Action + " " + f.Flag, At: now}); err != nil {
		return err
	}
	return outbox.Write(ctx, tx, caseMsg(c.ID, flagged(f, false, actor, now)))
}

func flagged(f store.Flag, cleared bool, actor string, at time.Time) *safetyv1.RiskFlagged {
	return &safetyv1.RiskFlagged{FlagId: f.ID, CaseId: f.CaseID, SubjectType: f.SubjectType, SubjectId: f.SubjectID,
		Flag: f.Flag, Action: f.Action, Reason: f.Reason, Cleared: cleared, Actor: actor, AtMs: at.UnixMilli()}
}

// Link is a share link as its owner sees it once.
type Link struct {
	Token   string
	Expires *time.Time
}

func hashToken(t string) []byte { h := sha256.Sum256([]byte(t)); return h[:] }

func newLink(ctx context.Context, tx pgx.Tx, tripID, owner string, now time.Time) (Link, error) {
	b := make([]byte, 16) // 128 bits (TSD §5.2)
	if _, err := rand.Read(b); err != nil {
		return Link{}, err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	return Link{Token: tok}, store.ReplaceLink(ctx, tx, hashToken(tok), tripID, owner, now)
}

var ended = []string{"COMPLETED", "CANCELLED"}

// CreateShareLink replaces the rider's live link for a running trip (SAF-FR-04).
func (s *Service) CreateShareLink(ctx context.Context, tripID, userID string) (Link, error) {
	if uuid.Validate(tripID) != nil {
		return Link{}, notFound(domain.ReasonTripNotFound, "trip not found")
	}
	t, err := s.Trips.Get(ctx, tripID)
	if errors.Is(err, ErrTripUnavailable) {
		return Link{}, apperr.Wrap(apperr.Unavailable, "", err)
	}
	if err != nil {
		return Link{}, err
	}
	if t.RiderID != userID {
		return Link{}, notFound(domain.ReasonTripNotFound, "trip not found")
	}
	if slices.Contains(ended, t.State) {
		return Link{}, apperr.New(apperr.FailedPrecondition, "TRIP_ENDED", "the trip has ended")
	}
	var l Link
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		l, err = newLink(ctx, tx, tripID, userID, s.now())
		return err
	})
	return l, err
}

// RevokeShareLink ends the rider's live link at once.
func (s *Service) RevokeShareLink(ctx context.Context, tripID, userID string) error {
	if !isUUID(tripID) || !isUUID(userID) {
		return nil // no link can exist: revoking is already done
	}
	return store.RevokeLinks(ctx, s.Store.Pool, tripID, userID, s.now())
}

func isUUID(s string) bool {
	return uuid.Validate(s) == nil
}

// SharedTrip is what a live share link resolves to.
type SharedTrip struct {
	TripID, State, DriverID string
	Expires                 *time.Time
	Arrives                 *time.Time // nil when not known
}

// ResolveShareLink serves the public share page (SAF-FR-04): the link's trip with its state
// and driver, read with trust-safety's own identity since the page has no signed-in user.
func (s *Service) ResolveShareLink(ctx context.Context, token string) (SharedTrip, error) {
	if token == "" || len(token) > 64 {
		return SharedTrip{}, notFound(domain.ReasonLinkNotFound, "link not found")
	}
	tripID, exp, err := store.ResolveLink(ctx, s.Store.Pool, hashToken(token), s.now())
	if errors.Is(err, store.ErrNotFound) {
		return SharedTrip{}, notFound(domain.ReasonLinkNotFound, "link not found")
	}
	if err != nil {
		return SharedTrip{}, err
	}
	t, err := s.Trips.Get(ctx, tripID)
	if err != nil {
		return SharedTrip{}, err
	}
	out := SharedTrip{TripID: tripID, State: t.State, DriverID: t.DriverID, Expires: exp}
	if at := s.arrival(ctx, tripID, t); !at.IsZero() {
		out.Arrives = &at
	}
	return out, nil
}

// TripEnded starts the share links' expiry (SAF-P-02 after the end) and schedules the
// trip-end evidence capture for the trip's open cases (§5.7); finalSeq is the trace's last
// point (0 when unknown).
func (s *Service) TripEnded(ctx context.Context, tripID string, at time.Time, finalSeq uint64) error {
	if !isUUID(tripID) {
		return nil
	}
	if err := store.ExpireLinks(ctx, s.Store.Pool, tripID, at.Add(s.params().ShareLinkExpiry)); err != nil {
		return err
	}
	return store.AddTripEndTasks(ctx, s.Store.Pool, tripID, finalSeq, s.now())
}

// CheckRisk (GO_ONLINE): DENY while the driver or the device has an uncleared suspension
// flag (TSD §13.2), mock location's included (§13.10); a rider's ADD_CARD and REFUND are counted (§13.12).
func (s *Service) CheckRisk(ctx context.Context, subjectType, subjectID, deviceID, riskContext string) (string, []string, error) {
	if subjectType == domain.SubjectRider && (riskContext == domain.RiskAddCard || riskContext == domain.RiskRefund) {
		return s.checkRider(ctx, subjectID, deviceID, riskContext)
	}
	if riskContext != domain.RiskGoOnline || subjectType != domain.SubjectDriver {
		return "ALLOW", nil, nil
	}
	var reasons []string
	for _, sub := range [][2]string{{domain.SubjectDriver, subjectID}, {domain.SubjectDevice, deviceID}} {
		if sub[1] == "" {
			continue
		}
		fs, err := store.OpenFlags(ctx, s.Store.Pool, sub[0], sub[1], domain.ActionSuspendDriver)
		if err != nil {
			return "", nil, err
		}
		for _, f := range fs {
			reasons = append(reasons, f.Flag)
		}
	}
	if len(reasons) > 0 {
		return "DENY", reasons, nil
	}
	return "ALLOW", nil, nil
}

// ImportFallback raises an SOS a BFF could not deliver (TSD §6); idempotent on the trip.
func (s *Service) ImportFallback(ctx context.Context, e *safetyv1.SosFallback) error {
	_, _, err := s.RaiseSos(ctx, e.GetTripId(), e.GetUserId(), e.GetRole(), e.GetPoint())
	if apperr.KindOf(err) == apperr.NotFound || apperr.KindOf(err) == apperr.Invalid {
		slog.WarnContext(ctx, "fallback SOS not imported", obs.TripID(e.GetTripId()), obs.Err(err))
		return nil
	}
	return err
}

// EscalateOverdue pages for cases not acknowledged in time, once each (TSD §5.6): P1 and P2
// to the safety lead (P1 also the incident pager), P3 and P4 to the partner's supervisor.
func (s *Service) EscalateOverdue(ctx context.Context) (int, error) {
	now := s.now()
	ids, err := store.AckOverdue(ctx, s.Store.Pool, now, 100)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		var c store.Case
		err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
			var err error
			if c, err = store.GetCase(ctx, tx, id, true); err != nil {
				return err
			}
			if c.Acked != nil || c.Escalated != nil || c.State == domain.Resolved {
				c.ID = ""
				return nil
			}
			c.Escalated = &now
			if err := store.SaveCase(ctx, tx, c); err != nil {
				return err
			}
			return store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "ESCALATED", Actor: "trust-safety",
				Text: "not acknowledged in time", At: now})
		})
		if err != nil {
			return n, err
		}
		if c.ID == "" {
			continue
		}
		n++
		breachN.Add(ctx, 1, metric.WithAttributes(attribute.Int("priority", c.Priority)))
		switch c.Priority {
		case 1:
			s.Pager.Page(ctx, PageLead, c.ID, 1)
			s.Pager.Page(ctx, PageIncident, c.ID, 1)
		case 2:
			s.Pager.Page(ctx, PageLead, c.ID, 2)
		default:
			s.Pager.Page(ctx, PageSupervisor, c.ID, c.Priority)
		}
	}
	return n, nil
}

// staff is the caller from ops-bff.
type staff struct {
	id   string
	lead bool
}

func caller(ctx context.Context) (staff, error) {
	id := grpcx.StaffID(ctx)
	if id == "" {
		return staff{}, apperr.New(apperr.PermissionDenied, "", "a staff caller is required")
	}
	return staff{id: id, lead: slices.Contains(grpcx.StaffRoles(ctx), domain.RoleLead)}, nil
}

func leadOnly(what string) error {
	return apperr.New(apperr.PermissionDenied, domain.ReasonLeadOnly, what+" needs a safety lead (SAF-BR-12)")
}

// change runs fn on a locked case and records its timeline entry.
func (s *Service) change(ctx context.Context, caseID string, fn func(tx pgx.Tx, c *store.Case, st staff, now time.Time) (store.Event, error)) (store.Case, error) {
	st, err := caller(ctx)
	if err != nil {
		return store.Case{}, err
	}
	if uuid.Validate(caseID) != nil {
		return store.Case{}, notFound(domain.ReasonCaseNotFound, "case not found")
	}
	now := s.now()
	var c store.Case
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		if c, err = store.GetCase(ctx, tx, caseID, true); errors.Is(err, store.ErrNotFound) {
			return notFound(domain.ReasonCaseNotFound, "case not found")
		} else if err != nil {
			return err
		}
		e, err := fn(tx, &c, st, now)
		if err != nil {
			return err
		}
		if err := store.SaveCase(ctx, tx, c); err != nil {
			return err
		}
		e.Actor, e.At = st.id, now
		return store.AppendEvent(ctx, tx, c.ID, e)
	})
	return c, err
}

func open(c *store.Case) error {
	if c.State == domain.Resolved {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonCaseResolved, "the case is resolved")
	}
	return nil
}

// Assign gives the case to a staff member (the caller when empty).
func (s *Service) Assign(ctx context.Context, caseID, assignee string) (store.Case, error) {
	return s.change(ctx, caseID, func(_ pgx.Tx, c *store.Case, st staff, _ time.Time) (store.Event, error) {
		if err := open(c); err != nil {
			return store.Event{}, err
		}
		if assignee == "" {
			assignee = st.id
		}
		c.Assignee = assignee
		if c.State == domain.Acked {
			c.State = domain.InProgress
		}
		return store.Event{Type: "ASSIGNED", Text: assignee}, nil
	})
}

// Ack acknowledges the case (SAF-BR-08); a first acknowledgement only.
func (s *Service) Ack(ctx context.Context, caseID string) (store.Case, error) {
	return s.change(ctx, caseID, func(_ pgx.Tx, c *store.Case, st staff, now time.Time) (store.Event, error) {
		if err := open(c); err != nil {
			return store.Event{}, err
		}
		if c.Acked != nil {
			return store.Event{Type: "ACK_REPEATED"}, nil
		}
		c.Acked, c.State = &now, domain.Acked
		if c.Assignee == "" {
			c.Assignee = st.id
		}
		if c.Kind == domain.KindSOS {
			ackS.Record(ctx, now.Sub(c.Opened).Seconds())
		}
		return store.Event{Type: "ACKED"}, nil
	})
}

// AddNote adds staff text to the timeline.
func (s *Service) AddNote(ctx context.Context, caseID, text string) (store.Case, error) {
	if text == "" || len(text) > 4000 {
		return store.Case{}, apperr.New(apperr.Invalid, "", "a note is 1 to 4000 characters")
	}
	return s.change(ctx, caseID, func(_ pgx.Tx, _ *store.Case, _ staff, _ time.Time) (store.Event, error) {
		return store.Event{Type: "NOTE", Text: text}, nil
	})
}

// Resolve closes the case; a P1 only by a safety lead, and not while a suspension it raised
// is open unless kept on purpose (SAF-BR-10/12).
func (s *Service) Resolve(ctx context.Context, caseID, code string, keepSuspension bool) (store.Case, error) {
	if code == "" {
		return store.Case{}, apperr.New(apperr.Invalid, "", "resolution_code is required")
	}
	return s.change(ctx, caseID, func(tx pgx.Tx, c *store.Case, st staff, now time.Time) (store.Event, error) {
		if err := open(c); err != nil {
			return store.Event{}, err
		}
		if domain.LeadOnlyResolve(c.Priority) && !st.lead {
			return store.Event{}, leadOnly("closing a P1 case")
		}
		fs, err := store.CaseFlags(ctx, tx, c.ID)
		if err != nil {
			return store.Event{}, err
		}
		for _, f := range fs {
			if f.Cleared == nil && f.Action == domain.ActionSuspendDriver && !keepSuspension {
				return store.Event{}, apperr.New(apperr.FailedPrecondition, domain.ReasonSuspensionOpen,
					"clear the driver's suspension first, or keep it on purpose")
			}
		}
		if c.Kind == domain.KindLostItem && code != domain.ResolutionReturned && code != domain.ResolutionNotReturn {
			return store.Event{}, apperr.New(apperr.Invalid, "", "a lost item closes RETURNED or NOT_RETURNED (SAF-BR-15)")
		}
		purge := now.Add(s.params().EvidenceRetention) // SAF-BR-13, SAF-P-07
		c.State, c.ResolvedAt, c.Resolution, c.PurgeAfter = domain.Resolved, &now, code, &purge
		if c.Acked == nil {
			c.Acked = &now
		}
		if err := outbox.Write(ctx, tx, caseMsg(c.ID, &safetyv1.CaseResolved{CaseId: c.ID, ResolutionCode: code,
			AtMs: now.UnixMilli()})); err != nil {
			return store.Event{}, err
		}
		text := code
		if keepSuspension {
			text += " (suspension kept)"
		}
		if c.Kind == domain.KindLostItem && code == domain.ResolutionNotReturn && c.DriverID != "" {
			if err := store.SaveCase(ctx, tx, *c); err != nil { // counted below
				return store.Event{}, err
			}
			if err := s.reviewNonReturns(ctx, tx, c.DriverID, now); err != nil {
				return store.Event{}, err
			}
		}
		return store.Event{Type: "RESOLVED", Text: text}, nil
	})
}

// TakeAction applies an action from a case: T1 suspends the case's driver.
func (s *Service) TakeAction(ctx context.Context, caseID, action, reason string) (store.Case, error) {
	if (action != domain.ActionSuspendDriver && action != domain.ActionBlockPair) || reason == "" {
		return store.Case{}, apperr.New(apperr.Invalid, "", "action SUSPEND_DRIVER or BLOCK_PAIR and a reason are required")
	}
	c, err := s.change(ctx, caseID, func(tx pgx.Tx, c *store.Case, st staff, now time.Time) (store.Event, error) {
		if err := open(c); err != nil {
			return store.Event{}, err
		}
		if c.DriverID == "" || (action == domain.ActionBlockPair && c.RiderID == "") {
			return store.Event{}, apperr.New(apperr.FailedPrecondition, "", "the case has no driver, or no rider to block")
		}
		if action == domain.ActionBlockPair {
			if _, err := store.AddBlock(ctx, tx, c.RiderID, c.DriverID, domain.BlockSafety, c.ID, now); err != nil {
				return store.Event{}, err
			}
		} else if err := s.raiseFlag(ctx, tx, *c, domain.FlagSafetyAction, reason, st.id, now); err != nil {
			return store.Event{}, err
		}
		return store.Event{Type: "ACTION", Text: action + ": " + reason}, nil
	})
	if err == nil && action == domain.ActionBlockPair {
		s.dropBlocks(ctx, c.RiderID)
	}
	return c, err
}

// ClearFlag clears a flag and undoes its action through the owner (SAF-BR-10); lead-only.
func (s *Service) ClearFlag(ctx context.Context, flagID, reason string) (store.Case, error) {
	st, err := caller(ctx)
	if err != nil {
		return store.Case{}, err
	}
	if uuid.Validate(flagID) != nil || reason == "" {
		return store.Case{}, apperr.New(apperr.Invalid, "", "flag_id and reason are required")
	}
	var caseID string
	now := s.now()
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		f, err := store.GetFlag(ctx, tx, flagID)
		if errors.Is(err, store.ErrNotFound) {
			return notFound(domain.ReasonFlagNotFound, "flag not found")
		} else if err != nil {
			return err
		}
		if f.Action == domain.ActionSuspendDriver && !st.lead {
			return leadOnly("clearing a suspension") // a promo block an agent may clear (§13.12)
		}
		caseID = f.CaseID
		if f.Cleared != nil {
			return nil
		}
		if err := store.ClearFlag(ctx, tx, f.ID, st.id, now); err != nil {
			return err
		}
		if f.CaseID != "" {
			if _, err := store.GetCase(ctx, tx, f.CaseID, true); err != nil {
				return err
			}
			if err := store.AppendEvent(ctx, tx, f.CaseID, store.Event{Type: "FLAG_CLEARED", Actor: st.id,
				Text: f.Flag + ": " + reason, At: now}); err != nil {
				return err
			}
		}
		return outbox.Write(ctx, tx, caseMsg(f.CaseID, flagged(f, true, st.id, now)))
	})
	if err != nil || caseID == "" {
		return store.Case{}, err
	}
	return store.GetCase(ctx, s.Store.Pool, caseID, false)
}

// Cases is the queue, or the latest resolved cases.
func (s *Service) Cases(ctx context.Context, state string, limit int) ([]store.Case, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return store.ListCases(ctx, s.Store.Pool, state == domain.Resolved, limit)
}

// Case is a case with its timeline and flags.
func (s *Service) Case(ctx context.Context, caseID string) (store.Case, []store.Event, []store.Flag, error) {
	if uuid.Validate(caseID) != nil {
		return store.Case{}, nil, nil, notFound(domain.ReasonCaseNotFound, "case not found")
	}
	c, err := store.GetCase(ctx, s.Store.Pool, caseID, false)
	if errors.Is(err, store.ErrNotFound) {
		return c, nil, nil, notFound(domain.ReasonCaseNotFound, "case not found")
	} else if err != nil {
		return c, nil, nil, err
	}
	tl, err := store.Timeline(ctx, s.Store.Pool, caseID)
	if err != nil {
		return c, nil, nil, err
	}
	fs, err := store.CaseFlags(ctx, s.Store.Pool, caseID)
	return c, tl, fs, err
}
