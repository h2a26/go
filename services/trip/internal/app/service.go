package app

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"github.com/h2a26/go/internal/params"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Deps are the service's collaborators. Positions, Paths, Routes, Actuals and Waiter may be nil.
type Deps struct {
	Store     Store
	Quotes    Quotes
	Fees      Fees
	Fares     Fares
	Actuals   Actuals
	Positions Positions
	Paths     Paths
	Routes    Routes
	Places    Places
	Waiter    FareWaiter
	Clock     clock.Clock
	Params    domain.Params
	// ParamSet, when set, is the parameter store (ADR-0018); Params is then unused.
	ParamSet *params.Set[domain.Params]
}

// Service implements the trip use cases.
type Service struct {
	Deps
	transitions metric.Int64Counter
	conflicts   metric.Int64Counter
	liveRoutes  metric.Int64Counter
}

// New returns the service.
func New(d Deps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	m := otel.Meter("github.com/h2a26/go/services/trip")
	tr, _ := m.Int64Counter("rh_trip_transitions_total", metric.WithDescription("Trip state changes"))
	cf, _ := m.Int64Counter("rh_trip_assign_conflicts_total", metric.WithDescription("Refused AssignDriver calls"))
	lr, _ := m.Int64Counter("rh_trip_live_routes_total", metric.WithDescription("GetLiveRoute and GetNavigation answers by kind and result"))
	return &Service{Deps: d, transitions: tr, conflicts: cf, liveRoutes: lr}
}

// CreateTrip is the CreateTrip request.
type CreateTrip struct {
	RequestID, RiderID, QuoteID, PaymentMethod, Note string
	SignedQuote                                      []byte // pricing's signed offer, for local verification
}

// CreateTrip books a quote (TRP-FR-01/02). It is idempotent by (rider, request_id): a
// retry returns the trip the first call created.
func (s *Service) CreateTrip(ctx context.Context, c CreateTrip) (*domain.Trip, error) {
	if c.RiderID == "" || c.QuoteID == "" || c.RequestID == "" {
		return nil, apperr.New(apperr.Invalid, "", "request_id, rider_id and quote_id are required")
	}
	note, err := domain.Note(c.Note)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%s|%s", c.RiderID, c.QuoteID, c.PaymentMethod, c.Note))
	scope, key := "CreateTrip", c.RiderID+":"+c.RequestID
	// A retry of a booking that went through returns its trip without claiming the quote
	// again, which would fail once the quote has expired.
	if prior, done, err := s.Store.Response(ctx, scope, key, h[:]); err != nil {
		return nil, err
	} else if done {
		return s.Store.Trip(ctx, string(prior))
	}
	q, err := s.Quotes.Claim(ctx, c.QuoteID, c.RiderID, c.RequestID, c.SignedQuote)
	if err != nil {
		return nil, err
	}
	if q.RiderID != c.RiderID {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonQuoteInvalid, "quote belongs to another rider")
	}
	from, to := s.names(ctx, q)
	now := s.Clock.Now()

	var t *domain.Trip
	var existing string
	err = s.Store.Tx(ctx, func(tx Tx) error {
		prior, done, err := tx.Request(ctx, scope, key, h[:])
		if err != nil || done {
			existing = string(prior)
			return err
		}
		blocked, err := tx.RiderBlocked(ctx, c.RiderID)
		if err != nil {
			return err
		}
		if blocked {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonUnpaidBalance, "rider has an unpaid balance")
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		code, err := s.claimCode(ctx, tx, id.String())
		if err != nil {
			return err
		}
		t, err = domain.New(id.String(), code, q, c.PaymentMethod, now)
		if err != nil {
			return err
		}
		t.PickupPlace, t.DropoffPlace, t.Note = from, to, note
		t.ParamsVersion = s.params().Ref
		if err := tx.ClaimQuote(ctx, q.ID, t.ID); err != nil {
			return err
		}
		if err := tx.ClaimRider(ctx, t.RiderID, t.ID); err != nil {
			return err
		}
		if err := tx.InsertTrip(ctx, t); err != nil {
			return err
		}
		if err := tx.Record(ctx, t.ID, t.Version, "TripRequested", domain.ActorRider, now); err != nil {
			return err
		}
		ev := []Event{
			lifecycle(t, &tripv1.TripRequested{TripId: t.ID, RiderId: t.RiderID, City: q.City, Tier: q.Tier,
				RegionId: q.RegionID, Pickup: ll(q.Pickup), Dropoff: ll(q.Dropoff), QuoteId: q.ID,
				UpfrontFareSen: q.FareSen, PaymentMethod: t.PaymentMethod, AtMs: now.UnixMilli(), Carried: carriedItems(q.Carried)}),
			jobRequested(t, false, nil, now),
		}
		if err := tx.Publish(ctx, append(ev, updates(ctx, t, "", now)...)...); err != nil {
			return err
		}
		return tx.Respond(ctx, scope, key, []byte(t.ID))
	})
	if err != nil {
		return nil, err
	}
	if existing != "" {
		return s.Store.Trip(ctx, existing)
	}
	s.logChange(ctx, t, "", "TripRequested")
	return t, nil
}

var codeEnc = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// claimCode picks an 8-character trip code (40 random bits, Crockford base32) not in use.
func (s *Service) claimCode(ctx context.Context, tx Tx, tripID string) (string, error) {
	for range 5 {
		r := uuid.New()
		code := codeEnc.EncodeToString(r[10:15])
		ok, err := tx.ClaimCode(ctx, code, tripID)
		if err != nil || ok {
			return code, err
		}
	}
	return "", fmt.Errorf("no free trip code after 5 tries")
}

// change runs one transition: lock the trip, let fn apply the domain rule and the
// side tables, then save, record and publish when it changed anything.
func (s *Service) change(ctx context.Context, tripID, typ, actor string,
	fn func(tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error)) (*domain.Trip, error) {
	now := s.Clock.Now()
	var t *domain.Trip
	var from domain.State
	var changed bool
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if t, err = tx.LockTrip(ctx, tripID); err != nil {
			return err
		}
		from = t.State
		var ev []Event
		if changed, ev, err = fn(tx, t, now); err != nil || !changed {
			return err
		}
		if err := tx.UpdateTrip(ctx, t); err != nil {
			return err
		}
		if err := tx.Record(ctx, t.ID, t.Version, typ, actor, now); err != nil {
			return err
		}
		return tx.Publish(ctx, ev...)
	})
	if err != nil {
		return nil, err
	}
	if changed {
		s.logChange(ctx, t, from, typ)
	}
	return t, nil
}

func (s *Service) logChange(ctx context.Context, t *domain.Trip, from domain.State, typ string) {
	s.transitions.Add(ctx, 1, metric.WithAttributes(attribute.String("from", string(from)), attribute.String("to", string(t.State))))
	slog.InfoContext(ctx, "trip changed", obs.TripID(t.ID), obs.RiderID(t.RiderID), obs.DriverID(t.DriverID),
		slog.String("event", typ), slog.String("from", string(from)), slog.String("to", string(t.State)),
		slog.Int("version", t.Version), slog.Int("search_round", t.SearchRound))
}

// AssignDriver makes the assignment authoritative (trip TSD §5.1, NFR §3 invariant 1): the
// trip must still be SEARCHING in the offer's round, and the driver must hold no other
// trip. Either refusal rolls everything back. pickupETAS is the pickup time of the offer.
func (s *Service) AssignDriver(ctx context.Context, tripID string, round int, offerID, driverID, vehicleID string, pickupETAS int) (*domain.Trip, error) {
	t, err := s.change(ctx, tripID, "DriverAssigned", domain.ActorDriver, func(tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		changed, err := t.Assign(round, driverID, vehicleID, pickupETAS, now)
		if err != nil || !changed {
			return false, nil, err
		}
		if err := tx.ClaimDriver(ctx, driverID, t.ID, now); err != nil {
			return false, nil, err
		}
		ev := lifecycle(t, &tripv1.DriverAssigned{TripId: t.ID, RiderId: t.RiderID, DriverId: driverID, VehicleId: vehicleID,
			OfferId: offerID, SearchRound: int32(round), Version: uint64(t.Version), AtMs: now.UnixMilli()})
		return true, append([]Event{ev}, updates(ctx, t, driverID, now)...), nil
	})
	if err != nil {
		s.conflicts.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", apperr.ReasonOf(err))))
	}
	return t, err
}

// positionFresh is how old a position may be for the arrival check (trip TSD §5.5).
const positionFresh = 15 * time.Second

// MarkArrived records the driver at pickup after the geofence check (TRP-FR-04). When
// location cannot answer, arrival is allowed and flagged ARRIVAL_UNVERIFIED.
func (s *Service) MarkArrived(ctx context.Context, tripID, driverID string) (*domain.Trip, error) {
	unverified := true
	cur, err := s.Store.Trip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	// The place matters once, for the trip's own driver: a retry after the arrival was
	// recorded, and anyone else, get the domain's answer whatever their position.
	if s.Positions != nil && cur.DriverID == driverID && cur.State == domain.DriverAssigned {
		car, at, err := s.Positions.Position(ctx, driverID)
		if err == nil && s.Clock.Now().Sub(at) <= positionFresh {
			if d := distanceM(car.At, cur.Quote.Pickup); d > s.params().ArrivalRadiusM {
				return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonNotAtPickup,
					fmt.Sprintf("driver is %.0f m from pickup", d))
			}
			unverified = false
		} else if err != nil {
			slog.WarnContext(ctx, "arrival not verified: location unavailable", obs.TripID(tripID), obs.DriverID(driverID), obs.Err(err))
		}
	}
	return s.change(ctx, tripID, "DriverArrived", domain.ActorDriver, func(_ Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		changed, err := t.Arrive(driverID, unverified, now)
		if err != nil || !changed {
			return false, nil, err
		}
		ev := lifecycle(t, &tripv1.DriverArrived{TripId: t.ID, DriverId: driverID, ArrivalUnverified: unverified,
			Version: uint64(t.Version), AtMs: now.UnixMilli()})
		return true, append([]Event{ev}, updates(ctx, t, driverID, now)...), nil
	})
}

// StartTrip begins the ride. The PIN check (SAF-FR-02) is not built yet.
func (s *Service) StartTrip(ctx context.Context, tripID, driverID string) (*domain.Trip, error) {
	return s.change(ctx, tripID, "TripStarted", domain.ActorDriver, func(_ Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		changed, err := t.Start(driverID, now)
		if err != nil || !changed {
			return false, nil, err
		}
		ev := lifecycle(t, &tripv1.TripStarted{TripId: t.ID, DriverId: driverID, Version: uint64(t.Version), AtMs: now.UnixMilli()})
		return true, append([]Event{ev}, updates(ctx, t, driverID, now)...), nil
	})
}

// CompleteTrip ends the ride and frees the driver and the rider at once. The fare is
// finalised afterwards from the trip's own TripCompleted (trip TSD §5.3); CompleteTrip
// waits up to Params.FareWait for it and otherwise returns the pending trip.
func (s *Service) CompleteTrip(ctx context.Context, tripID, driverID string, finalSeq int64, final domain.LatLng) (*domain.Trip, error) {
	var settled <-chan struct{}
	if s.Waiter != nil {
		var stop func()
		settled, stop = s.Waiter.Watch(tripID)
		defer stop()
	}
	t, err := s.complete(ctx, tripID, driverID, finalSeq, final)
	if err != nil || settled == nil || t.State != domain.CompletedPendingFare {
		return t, err
	}
	select {
	case <-settled:
		return s.Store.Trip(ctx, tripID)
	case <-time.After(s.params().FareWait):
		return t, nil
	case <-ctx.Done():
		return t, nil // the trip is complete; only the fare is not known yet
	}
}

func (s *Service) complete(ctx context.Context, tripID, driverID string, finalSeq int64, final domain.LatLng) (*domain.Trip, error) {
	return s.change(ctx, tripID, "TripCompleted", domain.ActorDriver, func(tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		changed, err := t.Complete(driverID, finalSeq, now)
		if err != nil || !changed {
			return false, nil, err
		}
		if err := tx.ReleaseDriver(ctx, driverID, t.ID); err != nil {
			return false, nil, err
		}
		if err := tx.ReleaseRider(ctx, t.RiderID, t.ID); err != nil {
			return false, nil, err
		}
		ev := lifecycle(t, &tripv1.TripCompleted{TripId: t.ID, RiderId: t.RiderID, DriverId: driverID,
			FinalSeq: uint64(finalSeq), FinalPoint: ll(final), Version: uint64(t.Version), AtMs: now.UnixMilli()})
		return true, append([]Event{ev}, updates(ctx, t, driverID, now)...), nil
	})
}

// CancelPreview is what a rider cancel would cost now.
type CancelPreview struct {
	FeeSen int64
	// FreeUntil is when the free window ends; zero when it does not apply.
	FreeUntil time.Time
	// FreeReasons cost nothing, whatever FeeSen is (TRP-BR-12).
	FreeReasons []string
}

// CancelPreview runs the rules of CancelByRider on a copy of the trip; nothing is written.
func (s *Service) CancelPreview(ctx context.Context, tripID, riderID string) (CancelPreview, error) {
	cur, err := s.Store.Trip(ctx, tripID)
	if err != nil {
		return CancelPreview{}, err
	}
	if cur.RiderID != riderID {
		return CancelPreview{}, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	sched, err := s.Fees.Schedule(ctx, cur.Quote)
	if err != nil {
		return CancelPreview{}, err
	}
	p, err := s.rules(ctx, cur)
	if err != nil {
		return CancelPreview{}, err
	}
	c := domain.RiderCancel{FeeSen: sched.CancellationFeeSen}
	s.whoIsLate(ctx, cur, p, &c)
	now := s.Clock.Now()
	t := *cur
	t.ReviewFlags = slices.Clone(cur.ReviewFlags)
	if _, err := t.CancelByRider(c, p, now); err != nil {
		return CancelPreview{}, err
	}
	out := CancelPreview{FeeSen: t.CancelFeeSen}
	if cur.State == domain.DriverAssigned || cur.State == domain.DriverArrived {
		out.FreeReasons = []string{domain.ReasonDriverAsked}
		if end := cur.AssignedAt.Add(p.FreeCancelWindow); end.After(now) {
			out.FreeUntil = end
		}
	}
	return out, nil
}

// CancelTrip applies the cancellation rules for the actor (TRP-BR-01..07 and 12). userID is the
// rider or driver cancelling; a user who is not on the trip gets TRIP_NOT_FOUND. shownFeeSen is
// the fee a rider saw; nil when the app did not say.
func (s *Service) CancelTrip(ctx context.Context, tripID, actor, userID, reason string, shownFeeSen *int64) (*domain.Trip, error) {
	cur, err := s.Store.Trip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	p, err := s.rules(ctx, cur)
	if err != nil {
		return nil, err
	}
	var sched FeeSchedule
	if actor == domain.ActorRider || actor == domain.ActorDriver && reason == domain.ReasonNoShow {
		if sched, err = s.Fees.Schedule(ctx, cur.Quote); err != nil {
			return nil, err
		}
	}
	byRider := domain.RiderCancel{Reason: reason, FeeSen: sched.CancellationFeeSen, ShownFeeSen: shownFeeSen}
	if actor == domain.ActorRider && userID == cur.RiderID {
		s.whoIsLate(ctx, cur, p, &byRider)
	}
	return s.change(ctx, tripID, "TripCancelled", actor, func(tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		from, driver := t.State, t.DriverID
		switch actor {
		case domain.ActorRider:
			if userID != t.RiderID {
				return false, nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
			}
			if t.DriverID != cur.DriverID { // another driver by now: what was found out is not about them
				byRider.Arriving, byRider.DroveAway = time.Time{}, false
			}
			if reason == domain.ReasonDriverAsked {
				var err error
				if byRider.EarlierClaims, err = tx.RiderCancels(ctx, t.RiderID, reason, now.Add(-p.DriverAskedWindow)); err != nil {
					return false, nil, err
				}
			}
			changed, err := t.CancelByRider(byRider, p, now)
			if err != nil || !changed {
				return false, nil, err
			}
		case domain.ActorDriver:
			r, err := t.CancelByDriver(userID, reason, sched.NoShowFeeSen, p, now)
			if err != nil || !r.Changed {
				return false, nil, err
			}
			if r.Redispatch { // TRP-BR-07: back to searching with priority, without this driver
				if err := tx.ReleaseDriver(ctx, r.LeftDriver, t.ID); err != nil {
					return false, nil, err
				}
				return true, []Event{
					// The round before this one is the driver's. Not TripCancelled: the trip goes on.
					lifecycle(t, &tripv1.DriverUnassigned{TripId: t.ID, RiderId: t.RiderID, DriverId: r.LeftDriver, Reason: reason,
						SearchRound: int32(t.SearchRound - 1), Version: uint64(t.Version), AtMs: now.UnixMilli()}),
					jobRequested(t, true, []string{r.LeftDriver}, now),
					tripUpdated(ctx, t, t.RiderID, deviceState(t.State), now),
					tripUpdated(ctx, t, r.LeftDriver, "CANCELLED", now),
				}, nil
			}
		case domain.ActorOps, domain.ActorSystem:
			changed, err := t.CancelByOps(actor, reason, now)
			if err != nil || !changed {
				return false, nil, err
			}
		default:
			return false, nil, apperr.New(apperr.Invalid, "", "actor must be RIDER, DRIVER, OPS or SYSTEM")
		}
		if from.HoldsDriver() {
			if err := tx.ReleaseDriver(ctx, driver, t.ID); err != nil {
				return false, nil, err
			}
		}
		if err := tx.ReleaseRider(ctx, t.RiderID, t.ID); err != nil {
			return false, nil, err
		}
		ev := []Event{lifecycle(t, &tripv1.TripCancelled{TripId: t.ID, RiderId: t.RiderID, DriverId: driver,
			Actor: actor, Reason: reason, FinalState: string(t.State), FeeSen: t.CancelFeeSen, FeePayer: "RIDER",
			Version: uint64(t.Version), AtMs: now.UnixMilli(), PaymentMethod: t.PaymentMethod,
			FeeCommissionMinor: sched.Commission(t.CancelFeeSen), City: t.Quote.City, Tier: t.Quote.Tier})}
		if from == domain.Searching || from == domain.DriverAssigned {
			ev = append(ev, jobCancelled(t, reason))
		}
		return true, append(ev, updates(ctx, t, driver, now)...), nil
	})
}

// NoDriverFound ends a search dispatch gave up on (TRP-BR-08). Redelivery and reports
// for an earlier search round change nothing.
func (s *Service) NoDriverFound(ctx context.Context, tripID string, round int) error {
	_, err := s.change(ctx, tripID, "NoDriverFound", domain.ActorSystem, func(tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		if !t.SearchExpired(round, now) {
			return false, nil, nil
		}
		return s.searchEnded(ctx, tx, t, now)
	})
	return err
}

// searchEnded frees the rider and tells the others that no ride comes: payments gives the
// card hold and a carried fee back, pricing the promo or voucher.
func (s *Service) searchEnded(ctx context.Context, tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
	if err := tx.ReleaseRider(ctx, t.RiderID, t.ID); err != nil {
		return false, nil, err
	}
	ev := lifecycle(t, &tripv1.TripCancelled{TripId: t.ID, RiderId: t.RiderID, Actor: domain.ActorSystem,
		Reason: domain.ReasonNoDriverFound, FinalState: string(t.State), FeePayer: "RIDER", Version: uint64(t.Version),
		AtMs: now.UnixMilli(), PaymentMethod: t.PaymentMethod, City: t.Quote.City, Tier: t.Quote.Tier})
	return true, append([]Event{ev}, updates(ctx, t, "", now)...), nil
}

// SweepLostSearches ends searches dispatch never answered: still SEARCHING after twice
// TRP-P-06, which is dispatch's own limit. A lost job would otherwise keep the rider from
// booking again. Dispatch is told too, in case it still has the job.
func (s *Service) SweepLostSearches(ctx context.Context) (int, error) {
	before := s.Clock.Now().Add(-2 * s.params().SearchLimit)
	ids, err := s.Store.LostSearches(ctx, before, 100)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		_, err := s.change(ctx, id, "NoDriverFound", domain.ActorSystem, func(tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
			if !t.UpdatedAt.Before(before) || !t.SearchExpired(t.SearchRound, now) {
				return false, nil, nil // it moved on meanwhile
			}
			n++
			changed, ev, err := s.searchEnded(ctx, tx, t, now)
			return changed, append(ev, jobCancelled(t, "SEARCH_LOST")), err
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// GetTrip reads a trip.
//
// An end user sees only a trip they ride or drive (conventions §5.1); anyone else gets
// TRIP_NOT_FOUND, as for a trip that does not exist.
func (s *Service) GetTrip(ctx context.Context, tripID string) (*domain.Trip, error) {
	t, err := s.Store.Trip(ctx, tripID)
	if err == nil && !authn.Owns(ctx, t.RiderID, t.DriverID) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	return t, err
}

// GetFareInputs returns a completed trip for its fare's inputs (refund fare review). It is
// for service callers: a user's token never reads it.
func (s *Service) GetFareInputs(ctx context.Context, tripID string) (*domain.Trip, error) {
	t, err := s.Store.Trip(ctx, tripID)
	if err == nil && (authn.FromContext(ctx) != nil || t.State != domain.Completed) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	return t, err
}

// GetActiveAssignment returns the trip holding the driver, or "".
func (s *Service) GetActiveAssignment(ctx context.Context, driverID string) (string, error) {
	return s.Store.ActiveAssignment(ctx, driverID)
}

// Pages of ListRiderTrips.
const (
	defaultPage = 20
	maxPage     = 50
)

// ListRiderTrips returns a page of the rider's rides, and where the next one starts ("" when there is none; trip TSD §5.11).
func (s *Service) ListRiderTrips(ctx context.Context, riderID, before string, size int) ([]domain.PastTrip, string, error) {
	if size <= 0 {
		size = defaultPage
	}
	size = min(size, maxPage)
	ts, err := s.Store.RiderTrips(ctx, riderID, before, size+1)
	if err != nil || len(ts) <= size {
		return ts, "", err
	}
	ts = ts[:size]
	return ts, ts[size-1].ID, nil
}

// GetActiveTrip returns the user's active trip as rider or driver, or nil.
func (s *Service) GetActiveTrip(ctx context.Context, userID string) (*domain.Trip, error) {
	id, err := s.Store.ActiveRiderTrip(ctx, userID)
	if err == nil && id == "" {
		id, err = s.Store.ActiveAssignment(ctx, userID)
	}
	if err != nil || id == "" {
		return nil, err
	}
	return s.Store.Trip(ctx, id)
}

// distanceM is the great-circle distance in metres.
func distanceM(a, b domain.LatLng) float64 { return geo.DistanceM(geo.Wire(a), geo.Wire(b)) }

// params is the active parameter set: the store's when there is one, else Params. Read
// it once per decision so the decision and the version it records agree.
func (s *Service) params() domain.Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}

// rules are the parameters trip t runs by: the version it was booked with, whatever is active now. A
// change of the waiting or cancelling rules therefore never reaches a rider and a driver who
// are already on their way (trip TSD §8). Ask before a transaction: it may read the store.
func (s *Service) rules(ctx context.Context, t *domain.Trip) (domain.Params, error) {
	now := s.params()
	if s.ParamSet == nil || t.ParamsVersion == "" || t.ParamsVersion == now.Ref {
		return now, nil // "": booked before trips kept their version
	}
	booked, err := s.ParamSet.AtRef(ctx, t.ParamsVersion)
	switch {
	case err == nil:
		return booked, nil
	case apperr.KindOf(err) == apperr.NotFound || apperr.KindOf(err) == apperr.Invalid:
		// It will never be readable; the trip must still end.
		slog.ErrorContext(ctx, "rules of the booking cannot be read; the rules of now apply", obs.TripID(t.ID),
			slog.String("params_version", t.ParamsVersion), obs.Err(err))
		return now, nil
	}
	return domain.Params{}, apperr.Wrap(apperr.Unavailable, "", err)
}
