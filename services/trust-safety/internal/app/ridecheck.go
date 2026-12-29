package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/ridecheck"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// Ride check (SAF-FR-05, TSD §5.3; slice T3 in §13.6).

// Topics of ride check.
const (
	TopicRideTrips = "safety.ridecheck.trips.v1"
	TopicDevice    = "device.outbound.v1"
)

// Routes give a trip's planned route: the encoded polyline (precision 6) of its quote, ""
// when there is none.
type Routes interface {
	Planned(ctx context.Context, tripID string) (string, error)
}

var (
	promptN, _ = meter.Int64Counter("rh_safety_ridecheck_prompts_total",
		metric.WithDescription("Ride check prompts sent to both parties"))
	escalateN, _ = meter.Int64Counter("rh_safety_ridecheck_escalations_total",
		metric.WithDescription("Ride checks that became safety cases"))
)

// myt is Malaysia time (no daylight saving) for "night" (SAF-P-01's hours).
var myt = time.FixedZone("MYT", 8*3600)

// TripStarted puts a trip under ride check (ts-trip-router). Without a planned route the
// trip still gets the long-stop check.
func (s *Service) TripStarted(ctx context.Context, tripID, driverID string, at time.Time) error {
	if !isUUID(tripID) || !isUUID(driverID) {
		return nil
	}
	t, err := s.Trips.Get(ctx, tripID)
	if apperr.KindOf(err) == apperr.NotFound {
		return nil
	} else if err != nil {
		return err
	}
	poly, err := s.Routes.Planned(ctx, tripID)
	if err != nil {
		slog.WarnContext(ctx, "planned route unavailable; long-stop check only", obs.TripID(tripID), obs.Err(err))
		poly = ""
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		changed, err := store.PutRideTrip(ctx, tx, store.RideTrip{DriverID: driverID, TripID: tripID, RiderID: t.RiderID,
			Polyline: poly, Started: at})
		if err != nil || !changed {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: TopicRideTrips, Key: driverID, Payload: &safetyv1.RideTripStarted{
			DriverId: driverID, TripId: tripID, RiderId: t.RiderID, Polyline: poly, AtMs: at.UnixMilli()}})
	})
}

// TripFinished ends a trip's ride check.
func (s *Service) TripFinished(ctx context.Context, tripID string, at time.Time) error {
	if !isUUID(tripID) {
		return nil
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		driver, err := store.EndRideTrip(ctx, tx, tripID)
		if err != nil || driver == "" {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: TopicRideTrips, Key: driver, Payload: &safetyv1.RideTripEnded{
			DriverId: driver, TripId: tripID, AtMs: at.UnixMilli()}})
	})
}

// RideTrips are the trips under ride check, for an instance handed partitions.
func (s *Service) RideTrips(ctx context.Context) ([]store.RideTrip, error) {
	return store.RideTrips(ctx, s.Store.Pool)
}

func prompt(userID string, p *safetyv1.RideCheckPrompted, now time.Time, traceparent string) outbox.Message {
	payload, _ := proto.Marshal(p)
	id, _ := uuid.NewV7()
	return outbox.Message{Topic: TopicDevice, Key: userID, Payload: &devicev1.OutboundMessage{
		UserId: userID, MustSee: true,
		Envelope: &devicev1.DeviceEnvelope{MsgId: id.String(), Type: "RideCheckPrompted", ServerTimeMs: now.UnixMilli(),
			ExpiresAtMs: p.GetAnswerByMs(), RequiresAck: true, Payload: payload, Traceparent: traceparent},
	}}
}

// PromptRideCheck asks both parties "Are you OK?" for a condition met on their trip, at most
// once per kind and trip in domain.RideCheckRepeat; false when it was not sent.
func (s *Service) PromptRideCheck(ctx context.Context, tripID, riderID, driverID, kind string) (bool, error) {
	now := s.now()
	sent := false
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		recent, err := store.RecentCheck(ctx, tx, tripID, kind, now.Add(-domain.RideCheckRepeat))
		if err != nil || recent {
			return err
		}
		c := store.Check{ID: uuid.NewString(), TripID: tripID, Kind: kind, RiderID: riderID, DriverID: driverID,
			Detected: now, AnswerBy: now.Add(domain.RideCheckAnswer)}
		if err := store.InsertCheck(ctx, tx, c); err != nil {
			return err
		}
		if kind == domain.CheckRouteDeviation { // SAF-BR-07 counts the trip against the driver
			if _, err := s.tripSignal(ctx, tx, tripID, domain.TripDeviated, driverID, now); err != nil {
				return err
			}
		}
		p := &safetyv1.RideCheckPrompted{CheckId: c.ID, TripId: tripID, Kind: kind, AnswerByMs: c.AnswerBy.UnixMilli()}
		tp := obs.Traceparent(ctx)
		for _, u := range []string{riderID, driverID} {
			if err := outbox.Write(ctx, tx, prompt(u, p, now, tp)); err != nil {
				return err
			}
		}
		sent = true
		return nil
	})
	if sent {
		promptN.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", kind)))
		slog.InfoContext(ctx, "ride check prompted", obs.TripID(tripID), "kind", kind)
	}
	return sent, err
}

// keep is the answer that stands: the first one, but help always counts.
func keep(before, answer string) string {
	if before == "" || answer == domain.AnswerNeedHelp {
		return answer
	}
	return before
}

// riderMustAnswer says whether the driver's OK leaves the check open for the rider: at night,
// or off the planned road (SAF-BR-18).
func (s *Service) riderMustAnswer(c store.Check) bool {
	p := s.params()
	return c.Kind == domain.CheckRouteDeviation || domain.Night(c.Detected.In(myt), p.PinFrom, p.PinTo)
}

// RespondRideCheck records a party's answer; NEED_HELP opens a P1 case at once, or raises the
// case already open; OK closes the check, the driver's only where one answer is enough.
func (s *Service) RespondRideCheck(ctx context.Context, checkID, userID, answer string) (string, error) {
	if answer != domain.AnswerOK && answer != domain.AnswerNeedHelp {
		return "", apperr.New(apperr.Invalid, "", "answer must be OK or NEED_HELP")
	}
	missing := notFound(domain.ReasonCheckNotFound, "ride check not found")
	if !isUUID(checkID) || !isUUID(userID) {
		return "", missing
	}
	now := s.now()
	var page *store.Case
	var caseID string
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		c, err := store.GetCheck(ctx, tx, checkID, true)
		if errors.Is(err, store.ErrNotFound) {
			return missing
		} else if err != nil {
			return err
		}
		var role, before string
		switch userID {
		case c.RiderID:
			role, before = "RIDER", c.RiderAnswer
			c.RiderAnswer = keep(before, answer)
		case c.DriverID:
			role, before = "DRIVER", c.DriverAnswer
			c.DriverAnswer = keep(before, answer)
		default:
			return missing
		}
		var cs store.Case
		if c.CaseID != "" {
			if cs, err = store.GetCase(ctx, tx, c.CaseID, true); err != nil {
				return err
			}
		}
		newHelp := answer == domain.AnswerNeedHelp && before != domain.AnswerNeedHelp
		switch {
		case c.CaseID != "" && (cs.State != domain.Resolved || !newHelp):
			// Already a case: the answer goes into its timeline, and a first call for help makes it
			// a P1 (SAF-BR-19).
			if err := store.AppendEvent(ctx, tx, c.CaseID, store.Event{Type: "RIDE_CHECK_ANSWER", Actor: role,
				Text: answer, At: now}); err != nil {
				return err
			}
			if !newHelp {
				break
			}
			if cs.Priority > 1 {
				cs.Priority = 1
				cs.AckBy, cs.ResolveBy = s.params().Due(1, now)
				if err := store.Reprioritize(ctx, tx, cs); err != nil {
					return err
				}
				if err := store.AppendEvent(ctx, tx, cs.ID, store.Event{Type: "PRIORITY_RAISED", Actor: role,
					Text: answer, At: now}); err != nil {
					return err
				}
			}
			page = &cs
		case newHelp:
			// No case yet, or one the team has already closed: help opens a new one.
			cs, err := s.escalate(ctx, tx, &c, 1, domain.AnswerNeedHelp, now)
			if err != nil {
				return err
			}
			page = &cs
		case c.Closed == nil && (role == "RIDER" || !s.riderMustAnswer(c)):
			c.Closed = &now
		}
		caseID = c.CaseID
		return store.SaveCheck(ctx, tx, c)
	})
	if err == nil && page != nil {
		s.pageCase(ctx, *page)
	}
	return caseID, err
}

// SweepRideChecks escalates checks nobody answered in time (job ts-ridecheck-sweep): P1 at
// night (SAF-P-01's hours, Malaysia time), P2 otherwise.
func (s *Service) SweepRideChecks(ctx context.Context) (int, error) {
	ids, err := store.ChecksDue(ctx, s.Store.Pool, s.now(), 100)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		now := s.now()
		var page *store.Case
		err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
			c, err := store.GetCheck(ctx, tx, id, true)
			if err != nil || c.Closed != nil {
				return err
			}
			if c.RiderAnswer != "" || (c.DriverAnswer != "" && !s.riderMustAnswer(c)) {
				c.Closed = &now
				return store.SaveCheck(ctx, tx, c)
			}
			priority := 2
			if domain.Night(now.In(myt), s.params().PinFrom, s.params().PinTo) {
				priority = 1
			}
			cs, err := s.escalate(ctx, tx, &c, priority, "NO_ANSWER", now)
			if err != nil {
				return err
			}
			page = &cs
			if c.DriverAnswer != "" { // the team should know that only the rider is silent
				if err := store.AppendEvent(ctx, tx, cs.ID, store.Event{Type: "RIDE_CHECK_ANSWER", Actor: "DRIVER",
					Text: c.DriverAnswer, At: now}); err != nil {
					return err
				}
			}
			return store.SaveCheck(ctx, tx, c)
		})
		if err != nil {
			return n, err
		}
		if page != nil {
			s.pageCase(ctx, *page)
			n++
		}
	}
	return n, nil
}

// escalate opens the check's case in tx (TSD §13.6): no risk flag, a ride check is not an
// allegation.
func (s *Service) escalate(ctx context.Context, tx pgx.Tx, c *store.Check, priority int, reason string, now time.Time) (store.Case, error) {
	p := s.params()
	ack, resolve := p.Due(priority, now)
	cs := store.Case{ID: uuid.NewString(), Kind: domain.KindRideCheck, Priority: priority, State: domain.Open, TripID: c.TripID,
		RiderID: c.RiderID, DriverID: c.DriverID, AckBy: ack, ResolveBy: resolve, Opened: now, ParamsVersion: p.Ref}
	cs, _, err := store.InsertCase(ctx, tx, cs)
	if err != nil {
		return store.Case{}, err
	}
	if err := store.AppendEvent(ctx, tx, cs.ID, store.Event{Type: "OPENED", Actor: "trust-safety",
		Text: c.Kind + ": " + reason, At: now}); err != nil {
		return store.Case{}, err
	}
	if err := store.AddTask(ctx, tx, cs.ID, domain.PhaseOpen, 0, now); err != nil {
		return store.Case{}, err
	}
	for _, m := range []outbox.Message{
		caseMsg(cs.ID, opened(cs)),
		caseMsg(cs.ID, &safetyv1.RideCheckEscalated{CheckId: c.ID, CaseId: cs.ID, TripId: c.TripID, Kind: c.Kind,
			Priority: int32(priority), Reason: reason, AtMs: now.UnixMilli()}), //nolint:gosec // 1..2
	} {
		if err := outbox.Write(ctx, tx, m); err != nil {
			return store.Case{}, err
		}
	}
	c.CaseID, c.Closed = cs.ID, &now
	escalateN.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", c.Kind), attribute.String("reason", reason)))
	return cs, nil
}

// pageCase pages the on-call queue, and the lead for a P1 (SAF-BR-12).
func (s *Service) pageCase(ctx context.Context, c store.Case) {
	s.Pager.Page(ctx, PageOnCall, c.ID, c.Priority)
	if c.Priority == 1 {
		s.Pager.Page(ctx, PageLead, c.ID, c.Priority)
	}
}

// RideThresholds are SAF-P-03 and SAF-P-04 in force.
func (s *Service) RideThresholds() ridecheck.Thresholds {
	p := s.params()
	return ridecheck.Thresholds{LongStop: p.LongStop, DeviationM: float64(p.DeviationM)}
}
