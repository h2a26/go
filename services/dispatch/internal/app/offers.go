package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/dispatch/internal/domain"
)

// Budgets of the calls inside AcceptOffer (p99 < 150 ms).
const (
	AssignTimeout  = 2 * time.Second
	VehicleTimeout = 150 * time.Millisecond
)

// ownedOffer locks the offer and checks it is the driver's. Another driver's offer is
// answered as NOT_OFFER_RECIPIENT, a missing one as OFFER_NOT_FOUND.
func ownedOffer(ctx context.Context, tx Tx, offerID, driverID string) (*domain.Offer, error) {
	o, err := tx.LockOffer(ctx, offerID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.New(apperr.NotFound, domain.ReasonOfferNotFound, "offer not found")
	}
	if o.DriverID != driverID {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonNotOfferRecipient, "offer is for another driver")
	}
	return o, nil
}

// AcceptOffer runs TSD §5.3 on any pod: OFFERED → ACCEPTING in the database, then trip's
// AssignDriver, then ACCEPTED or WITHDRAWN. A retry finds ACCEPTED (returns the trip) or
// ACCEPTING (assigns again; AssignDriver is idempotent for the same driver and round).
func (s *Service) AcceptOffer(ctx context.Context, offerID, driverID, requestID string) (string, error) {
	if !ids(offerID, driverID) {
		return "", apperr.New(apperr.Invalid, "", "offer_id and driver_id must be UUIDs")
	}
	var o *domain.Offer
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if o, err = ownedOffer(ctx, tx, offerID, driverID); err != nil {
			return err
		}
		now := s.now()
		switch o.State {
		case domain.OfferAccepted, domain.OfferAccepting:
			return nil
		case domain.OfferOffered:
			if !s.params().AcceptableAt(o.ExpiresAt, now) {
				return apperr.New(apperr.FailedPrecondition, domain.ReasonOfferExpired, "offer expired")
			}
			o.State, o.AcceptingAt = domain.OfferAccepting, now
			return tx.UpdateOffer(ctx, *o)
		case domain.OfferExpired:
			return apperr.New(apperr.FailedPrecondition, domain.ReasonOfferExpired, "offer expired")
		}
		return apperr.New(apperr.FailedPrecondition, domain.ReasonOfferNotOpen, "offer is "+o.State)
	})
	if err != nil {
		return "", err
	}
	if o.State == domain.OfferAccepted {
		return o.JobID, nil
	}

	vctx, cancel := context.WithTimeout(ctx, VehicleTimeout)
	vehicle, verr := s.Drivers.Vehicle(vctx, driverID)
	cancel()
	if verr != nil {
		// Trip records the assignment without the vehicle; the rider app reads it from
		// driver-supply's card when it shows the driver.
		slogWarn(ctx, "vehicle unknown at accept", o, verr)
	}
	actx, cancel := context.WithTimeout(ctx, AssignTimeout)
	err = s.Trips.Assign(actx, o.JobID, o.Round, o.ID, driverID, vehicle, o.PickupETAS)
	cancel()
	switch {
	case err == nil:
		if err := s.confirm(ctx, o.ID); err != nil {
			return "", err
		}
		slogInfo(ctx, "offer accepted", o)
		return o.JobID, nil
	case apperr.KindOf(err) == apperr.FailedPrecondition || apperr.KindOf(err) == apperr.NotFound:
		reason := domain.ReasonNotSearching
		if r := apperr.ReasonOf(err); r == "DRIVER_ALREADY_ASSIGNED" {
			reason = r
		}
		if werr := s.abandon(ctx, o.ID, domain.WithdrawNotSearching); werr != nil {
			return "", werr
		}
		slogInfo(ctx, "accept refused by trip", o, "reason", apperr.ReasonOf(err))
		return "", apperr.New(apperr.FailedPrecondition, reason, "trip no longer needs this driver")
	}
	// Trip unavailable: the offer stays ACCEPTING, the app shows "Confirming…" and
	// retries; the region owner repairs it from trip if nobody comes back (TSD §5.3).
	return "", err
}

// confirm records an assignment trip accepted: offer ACCEPTED, job ASSIGNED.
func (s *Service) confirm(ctx context.Context, offerID string) error {
	var o *domain.Offer
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if o, err = tx.LockOffer(ctx, offerID); err != nil || o == nil {
			return err
		}
		// WITHDRAWN only by a repair that ran while trip was still assigning: trip's answer wins.
		if o.State != domain.OfferAccepting && (o.State != domain.OfferWithdrawn || o.Reason != domain.WithdrawAcceptAbandoned) {
			o = nil
			return nil
		}
		now := s.now()
		o.State, o.ClosedAt, o.Reason = domain.OfferAccepted, now, ""
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		j, ok, err := tx.LockJob(ctx, o.JobID)
		if err != nil {
			return err
		}
		if ok && j.Round == o.Round && j.State == domain.JobSearching {
			j.State = domain.JobAssigned
			if err := tx.UpdateJob(ctx, j); err != nil {
				return err
			}
		}
		return tx.Publish(ctx,
			lifecycle(o.JobID, &dispatchv1.OfferAccepted{OfferId: o.ID, JobId: o.JobID, SearchRound: o.Round, DriverId: o.DriverID, AtMs: now.UnixMilli()}),
			closed(o, domain.OfferAccepted))
	})
	if err == nil && o != nil {
		s.outcome(ctx, "accepted")
		if err := s.Timeouts.Reset(ctx, o.DriverID); err != nil {
			slogWarn(ctx, "timeout counter not reset", o, err)
		}
	}
	return err
}

// abandon withdraws an ACCEPTING offer trip refused (or that nobody confirmed) and frees
// the driver.
func (s *Service) abandon(ctx context.Context, offerID, reason string) error {
	var o *domain.Offer
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if o, err = tx.LockOffer(ctx, offerID); err != nil || o == nil {
			return err
		}
		if o.State != domain.OfferAccepting {
			o = nil
			return nil
		}
		now := s.now()
		o.State, o.ClosedAt, o.Reason = domain.OfferWithdrawn, now, reason
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		return tx.Publish(ctx, append(s.withdrawn(ctx, o, reason, now), closed(o, domain.OfferWithdrawn))...)
	})
	if err == nil && o != nil {
		s.outcome(ctx, "withdrawn")
		s.release(ctx, o)
	}
	return err
}

// DeclineOffer closes an OFFERED offer at the driver's request; no penalty (DSP-BR-04).
// A repeated decline is a no-op.
func (s *Service) DeclineOffer(ctx context.Context, offerID, driverID, reason string) error {
	if !ids(offerID, driverID) {
		return apperr.New(apperr.Invalid, "", "offer_id and driver_id must be UUIDs")
	}
	var o *domain.Offer
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if o, err = ownedOffer(ctx, tx, offerID, driverID); err != nil {
			return err
		}
		switch o.State {
		case domain.OfferDeclined:
			o = nil
			return nil
		case domain.OfferOffered:
		default:
			return apperr.New(apperr.FailedPrecondition, domain.ReasonOfferNotOpen, "offer is "+o.State)
		}
		now := s.now()
		o.State, o.ClosedAt, o.Reason = domain.OfferDeclined, now, reason
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		return tx.Publish(ctx,
			lifecycle(o.JobID, &dispatchv1.OfferDeclined{OfferId: o.ID, JobId: o.JobID, SearchRound: o.Round, DriverId: o.DriverID,
				Reason: reason, AtMs: now.UnixMilli()}),
			closed(o, domain.OfferDeclined))
	})
	if err == nil && o != nil {
		s.outcome(ctx, "declined")
		s.release(ctx, o)
		if err := s.Timeouts.Reset(ctx, o.DriverID); err != nil {
			slogWarn(ctx, "timeout counter not reset", o, err)
		}
		slogInfo(ctx, "offer declined", o)
	}
	return err
}

// ActiveOffer is the driver's open offer as the app shows it, with the time left on the
// server clock (device Sync(), Flow 4). nil when there is none.
func (s *Service) ActiveOffer(ctx context.Context, driverID string) (*devicev1.OfferCreated, time.Duration, string, error) {
	if !ids(driverID) {
		return nil, 0, "", apperr.New(apperr.Invalid, "", "driver_id must be a UUID")
	}
	o, err := s.Store.ActiveOffer(ctx, driverID)
	if err != nil || o == nil {
		return nil, 0, "", err
	}
	now := s.now()
	if o.State == domain.OfferOffered && !s.params().AcceptableAt(o.ExpiresAt, now) {
		return nil, 0, "", nil // the owner is about to expire it
	}
	var oc devicev1.OfferCreated
	if err := proto.Unmarshal(o.Payload, &oc); err != nil {
		return nil, 0, "", err
	}
	return &oc, domain.Remaining(o.ExpiresAt, now), o.State, nil
}

// Explain returns a job's decision trail (ExplainJob).
func (s *Service) Explain(ctx context.Context, jobID string) (domain.Job, []domain.Offer, []*dispatchv1.DecisionLogged, error) {
	if !ids(jobID) {
		return domain.Job{}, nil, nil, apperr.New(apperr.Invalid, "", "job_id must be a UUID")
	}
	return s.Store.Explain(ctx, jobID)
}

// Delivered starts an offer's 15-second countdown from the device's ack (TSD §5.4). Only
// the first ack counts, and only the offer's own driver's.
func (s *Service) Delivered(ctx context.Context, offerID, userID string, at time.Time) error {
	if !ids(offerID, userID) {
		return apperr.New(apperr.Invalid, "", "offer_id and user_id must be UUIDs")
	}
	return s.Store.Tx(ctx, func(tx Tx) error {
		o, err := tx.LockOffer(ctx, offerID)
		if err != nil || o == nil || o.DriverID != userID || o.State != domain.OfferOffered || !o.DeliveredAt.IsZero() {
			return err
		}
		at = at.UTC()
		if at.Before(o.CreatedAt) {
			at = o.CreatedAt // gateway clock behind ours
		}
		o.DeliveredAt, o.ExpiresAt = at, s.params().ExpiresAfterDelivery(at, o.HardCapAt)
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		return tx.Publish(ctx, mailbox(o, &dispatchv1.OfferDelivered{JobId: o.JobID, OfferId: o.ID,
			ExpiresAtMs: o.ExpiresAt.UnixMilli(), RegionId: o.RegionID}))
	})
}

// DriverGone withdraws the open offer of a driver who went offline or was suspended
// (TSD §5.5). An offer already ACCEPTING is left to the accept, which trip decides.
func (s *Service) DriverGone(ctx context.Context, driverID, why string) error {
	if !ids(driverID) {
		return nil
	}
	var o *domain.Offer
	err := s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if o, err = tx.LockDriverOffer(ctx, driverID); err != nil || o == nil {
			return err
		}
		if o.State != domain.OfferOffered {
			o = nil
			return nil
		}
		now := s.now()
		o.State, o.ClosedAt, o.Reason = domain.OfferWithdrawn, now, domain.WithdrawDriverOffline
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		return tx.Publish(ctx, append(s.withdrawn(ctx, o, domain.WithdrawDriverOffline, now), closed(o, domain.OfferWithdrawn))...)
	})
	if err == nil && o != nil {
		s.outcome(ctx, "withdrawn")
		s.release(ctx, o)
		slogInfo(ctx, "offer withdrawn: driver left", o, "why", why)
	}
	return err
}

// JobRequested stores a job's search round (TSD §5.1). A newer round replaces the job's
// state and withdraws an offer still open from the old round; a round already seen
// changes nothing. It reports whether the job changed.
func (s *Service) JobRequested(ctx context.Context, j domain.Job) (bool, error) {
	if !ids(j.ID, j.RiderID) || j.Round < 1 || j.Tier == "" || !j.Pickup.Valid() {
		return false, apperr.New(apperr.Invalid, "", "job_id, rider_id, search_round, tier and pickup are required")
	}
	j.State = domain.JobSearching
	j.DeadlineAt = s.params().Deadline(j.RequestedAt)
	var gone *domain.Offer
	changed := false
	err := s.Store.Tx(ctx, func(tx Tx) error {
		cur, ok, err := tx.LockJob(ctx, j.ID)
		if err != nil {
			return err
		}
		if !ok {
			j.CreatedAt = s.now()
			changed = true
			return tx.InsertJob(ctx, j)
		}
		if cur.Round >= j.Round {
			return nil
		}
		j.CreatedAt, changed = cur.CreatedAt, true
		if err := tx.UpdateJob(ctx, j); err != nil {
			return err
		}
		o, err := tx.LockOpenOffer(ctx, j.ID)
		if err != nil || o == nil || o.State != domain.OfferOffered {
			return err
		}
		now := s.now()
		o.State, o.ClosedAt, o.Reason = domain.OfferWithdrawn, now, domain.WithdrawNewSearchRound
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		gone = o
		return tx.Publish(ctx, s.withdrawn(ctx, o, domain.WithdrawNewSearchRound, now)...)
	})
	if err == nil && gone != nil {
		s.release(ctx, gone)
	}
	if err == nil && changed {
		slog.InfoContext(ctx, "job searching", obs.TripID(j.ID), "search_round", j.Round, "region", j.RegionID,
			obs.Tier(j.Tier), "priority", j.Priority)
	}
	return changed, err
}

// JobCancelled ends a job's search and withdraws its OFFERED offer (TSD §5.5). An
// ACCEPTING offer is left to the accept: trip refuses it, since the trip was cancelled.
func (s *Service) JobCancelled(ctx context.Context, jobID string, round int32) (bool, error) {
	if !ids(jobID) {
		return false, apperr.New(apperr.Invalid, "", "job_id must be a UUID")
	}
	var gone *domain.Offer
	changed := false
	err := s.Store.Tx(ctx, func(tx Tx) error {
		j, ok, err := tx.LockJob(ctx, jobID)
		if err != nil || !ok || j.Round > round || j.State != domain.JobSearching {
			return err
		}
		j.State, changed = domain.JobCancelled, true
		if err := tx.UpdateJob(ctx, j); err != nil {
			return err
		}
		o, err := tx.LockOpenOffer(ctx, jobID)
		if err != nil || o == nil || o.State != domain.OfferOffered {
			return err
		}
		now := s.now()
		o.State, o.ClosedAt, o.Reason = domain.OfferWithdrawn, now, domain.WithdrawJobCancelled
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		gone = o
		return tx.Publish(ctx, s.withdrawn(ctx, o, domain.WithdrawJobCancelled, now)...)
	})
	if err == nil && gone != nil {
		s.outcome(ctx, "withdrawn")
		s.release(ctx, gone)
	}
	if err == nil && changed {
		slog.InfoContext(ctx, "job cancelled", obs.TripID(jobID), "search_round", round)
	}
	return changed, err
}

// ids reports whether every id is a UUID, as the database stores them.
func ids(vs ...string) bool {
	for _, v := range vs {
		if _, err := uuid.Parse(v); err != nil {
			return false
		}
	}
	return true
}
