package app

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/dispatch/internal/domain"
	"github.com/h2a26/go/services/dispatch/internal/geo"
)

// ReasonConsecutiveTimeouts is driver-supply's offline reason for DSP-BR-05.
const ReasonConsecutiveTimeouts = "CONSECUTIVE_TIMEOUTS"

var tracer = otel.Tracer("github.com/h2a26/go/services/dispatch")

// Region is the matching state of one dispatch region, owned by one pod at a time
// (ADR-0009): the region's open jobs, the open offer of each, and the candidates left
// from the last search. The database is the truth; Touch reloads a job from it, so a
// message lost or a region moved between pods costs a search, never a wrong offer.
//
// Region is not safe for concurrent use: the runtime (Regions) calls it from one
// goroutine. Advance does the time-driven work (offer, expire, repair, give up) and says
// when it next has some, so tests drive it with a fake clock.
type Region struct {
	s    *Service
	ID   int32
	jobs map[string]*run
}

// run is one job's search as the owner sees it.
type run struct {
	job     domain.Job
	found   bool
	offer   *domain.Offer // open offer, or nil
	offered map[string]bool
	attempt int32
	// Candidates still to try from the last search, best first.
	cands        []domain.Scored
	searches     int32
	searchedAt   time.Time
	sinceRefresh int
	retryAt      time.Time // no eligible driver: search again from here
	repairAt     time.Time // ACCEPTING offer: ask trip from here
	trace        trace.SpanContext
}

// NewRegion is an empty region; Load fills it.
func (s *Service) NewRegion(id int32) *Region {
	return &Region{s: s, ID: id, jobs: map[string]*run{}}
}

// Load reads the region's open jobs, for a new owner.
func (r *Region) Load(ctx context.Context) error {
	ids, err := r.s.Store.OpenJobs(ctx, r.ID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := r.Touch(ctx, id); err != nil {
			return err
		}
	}
	slog.InfoContext(ctx, "region loaded", "region", r.ID, "jobs", len(r.jobs))
	return nil
}

// Jobs is the number of jobs the region tracks.
func (r *Region) Jobs() int { return len(r.jobs) }

// Touch reloads a job after something changed it: a new round, a cancel, an offer closed
// or delivered on some pod. The caller's trace is kept for the job's next steps.
func (r *Region) Touch(ctx context.Context, jobID string) error {
	j, found, err := r.s.Store.Job(ctx, jobID)
	if err != nil {
		return err
	}
	o, err := r.s.Store.OpenOffer(ctx, jobID)
	if err != nil {
		return err
	}
	cur := r.jobs[jobID]
	if (!found || j.State != domain.JobSearching) && o == nil {
		delete(r.jobs, jobID)
		return nil
	}
	if found && j.RegionID != r.ID {
		delete(r.jobs, jobID) // moved region: its new partition's owner has it
		return nil
	}
	if cur == nil || (found && cur.job.Round != j.Round) {
		cur = &run{offered: map[string]bool{}}
		r.jobs[jobID] = cur
	}
	cur.job, cur.found, cur.offer = j, found, o
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		cur.trace = sc
	}
	if o != nil && o.State == domain.OfferAccepting && cur.repairAt.IsZero() {
		cur.repairAt = o.AcceptingAt.Add(r.s.params().RepairAccepting)
	}
	if o == nil || o.State != domain.OfferAccepting {
		cur.repairAt = time.Time{}
	}
	if o == nil {
		cur.retryAt = time.Time{} // an offer just closed: the next candidate goes now
	}
	return nil
}

// Advance does every job's due work at the clock's now, priority jobs first and then
// oldest first (DSP-BR-07), and returns when work is next due (zero when there is none).
func (r *Region) Advance(ctx context.Context) time.Time {
	order := make([]*run, 0, len(r.jobs))
	for _, j := range r.jobs {
		order = append(order, j)
	}
	slices.SortFunc(order, func(a, b *run) int {
		if a.job.Before(b.job) {
			return -1
		}
		if b.job.Before(a.job) {
			return 1
		}
		return 0
	})
	var next time.Time
	for _, j := range order {
		w := r.step(ctx, j)
		if !w.IsZero() && (next.IsZero() || w.Before(next)) {
			next = w
		}
	}
	return next
}

// step moves one job on and returns when it next needs attention.
func (r *Region) step(ctx context.Context, j *run) time.Time {
	p, now := r.s.params(), r.s.now()
	ctx = trace.ContextWithRemoteSpanContext(ctx, j.trace)
	if o := j.offer; o != nil {
		switch {
		case o.State == domain.OfferOffered && now.After(p.Closes(o.ExpiresAt)):
			r.expire(ctx, j)
		case o.State == domain.OfferAccepting && !now.Before(j.repairAt):
			r.repair(ctx, j)
		}
	}
	if j.offer != nil {
		if j.offer.State == domain.OfferOffered {
			return p.Closes(j.offer.ExpiresAt).Add(time.Millisecond)
		}
		return j.repairAt
	}
	if !j.found || j.job.State != domain.JobSearching {
		delete(r.jobs, j.job.ID)
		return time.Time{}
	}
	if !now.Before(j.job.DeadlineAt) {
		r.noDriver(ctx, j)
		return time.Time{}
	}
	if now.Before(j.retryAt) {
		return j.retryAt
	}
	r.offerNext(ctx, j)
	switch {
	case j.offer != nil:
		return p.Closes(j.offer.ExpiresAt).Add(time.Millisecond)
	case !r.tracked(j):
		return time.Time{}
	case j.retryAt.After(j.job.DeadlineAt):
		return j.job.DeadlineAt
	}
	return j.retryAt
}

func (r *Region) tracked(j *run) bool { return r.jobs[j.job.ID] == j }

// offerNext offers the job to the best candidate it can lock, searching again when the
// candidates are used up or stale (DSP-FR-05).
func (r *Region) offerNext(ctx context.Context, j *run) {
	ctx, span := tracer.Start(ctx, "dispatch offer")
	defer span.End()
	p, now := r.s.params(), r.s.now()
	if len(j.cands) == 0 || j.sinceRefresh >= p.RefreshAfterOffers || now.Sub(j.searchedAt) >= p.RefreshAfter {
		if err := r.search(ctx, j); err != nil {
			slog.WarnContext(ctx, "search failed", obs.TripID(j.job.ID), "region", r.ID, obs.Err(err))
			j.retryAt = now.Add(p.RetryEmpty)
			return
		}
	}
	for len(j.cands) > 0 {
		c := j.cands[0]
		j.cands = j.cands[1:]
		if j.offered[c.DriverID] {
			continue
		}
		done, err := r.offer(ctx, j, c)
		if err != nil {
			slog.WarnContext(ctx, "offer failed", obs.TripID(j.job.ID), obs.DriverID(c.DriverID), obs.Err(err))
			j.retryAt = r.s.now().Add(p.RetryEmpty)
			return
		}
		if done || !r.tracked(j) {
			return
		}
	}
	j.retryAt = r.s.now().Add(p.RetryEmpty)
}

// search asks location for drivers near the pickup, ranks them and logs the decision.
func (r *Region) search(ctx context.Context, j *run) error {
	ctx, span := tracer.Start(ctx, "dispatch search", trace.WithAttributes(attribute.Int("search_round", int(j.job.Round))))
	defer span.End()
	p, now := r.s.params(), r.s.now()
	cs, err := r.s.Supply.Nearby(ctx, NearbyQuery{Pickup: j.job.Pickup, Tier: j.job.Tier, Limit: p.Candidates,
		MaxAge: p.MaxPingAge, RadiusM: p.MaxRadiusM, CashOnly: j.job.PaymentIsCash})
	if err != nil {
		return err
	}
	offered, err := r.s.Store.OfferedDrivers(ctx, j.job.ID, j.job.Round)
	if err != nil {
		return err
	}
	for _, d := range offered {
		j.offered[d] = true
	}
	j.attempt = int32(len(j.offered))
	etas, estimated := r.etas(ctx, j.job.Pickup, cs)
	ranked := p.Rank(j.job, cs, etas, j.offered, r.s.blocked(ctx, j.job.RiderID), now)
	j.cands, j.searchedAt, j.sinceRefresh = domain.Eligible(ranked), now, 0
	j.searches++
	r.s.m.candidates.Record(ctx, float64(len(cs)), metric.WithAttributes(attribute.String("tier", j.job.Tier)))
	span.SetAttributes(attribute.Int("candidates", len(cs)), attribute.Int("eligible", len(j.cands)))

	d := &dispatchv1.DecisionLogged{JobId: j.job.ID, SearchRound: j.job.Round, Search: j.searches, RegionId: r.ID,
		Tier: j.job.Tier, EtaEstimated: estimated, AtMs: now.UnixMilli()}
	for _, s := range ranked {
		d.Candidates = append(d.Candidates, &dispatchv1.Candidate{DriverId: s.DriverID, DistanceM: int32(s.DistanceM),
			PickupEtaS: uint32(s.ETAS), Score: s.Score, HeadingPenaltyS: s.HeadingPenaltyS, IdleBonusS: s.IdleBonusS,
			Filtered: s.Filtered})
	}
	if err := r.s.Store.RecordDecision(ctx, d); err != nil {
		slog.WarnContext(ctx, "decision not recorded", obs.TripID(j.job.ID), obs.Err(err))
	}
	r.s.Decisions.Log(ctx, d)
	return nil
}

// etas are pickup ETAs from maps, or straight-line estimates when it is absent or fails.
func (r *Region) etas(ctx context.Context, pickup geo.Point, cs []domain.Candidate) ([]int, bool) {
	if len(cs) == 0 {
		return nil, false
	}
	if r.s.Maps != nil {
		from := make([]geo.Point, len(cs))
		for i, c := range cs {
			from[i] = c.Position
		}
		if etas, err := r.s.Maps.ETAs(ctx, from, pickup); err == nil && len(etas) == len(cs) {
			return etas, false
		} else if err != nil {
			slog.WarnContext(ctx, "maps ETAs failed; using straight-line estimates", obs.Err(err))
		}
	}
	r.s.m.fallback.Add(ctx, 1)
	out := make([]int, len(cs))
	for i, c := range cs {
		out[i] = r.s.params().EstimateETAS(float64(c.DistanceM))
	}
	return out, true
}

// offer locks the driver and records the offer with its frames (TSD §5.2). done false
// means this driver could not be offered and the next one should be tried.
func (r *Region) offer(ctx context.Context, j *run, c domain.Scored) (done bool, err error) {
	p := r.s.params()
	lockVer, ok, err := r.s.Locks.Lock(ctx, c.DriverID, c.StateVer, p.LockTTL)
	if err != nil || !ok {
		return false, err // taken or changed since the search
	}
	now := r.s.now()
	hardCap, expires := p.NewOfferTimes(now)
	id, _ := uuid.NewV7()
	o := domain.Offer{ID: id.String(), JobID: j.job.ID, Round: j.job.Round, RegionID: r.ID, DriverID: c.DriverID,
		State: domain.OfferOffered, Attempt: j.attempt + 1, CreatedAt: now, HardCapAt: hardCap, ExpiresAt: expires,
		PickupETAS: c.ETAS, Score: c.Score, ParamsVersion: p.Version, LockVer: lockVer}
	o.Payload = mustMarshal(r.offerCreated(j.job, o, now))

	stale := false
	err = r.s.Store.Tx(ctx, func(tx Tx) error {
		cur, ok, err := tx.LockJob(ctx, j.job.ID)
		if err != nil {
			return err
		}
		if !ok || cur.Round != j.job.Round || cur.State != domain.JobSearching {
			stale = true
			return nil
		}
		if err := tx.InsertOffer(ctx, o); err != nil {
			return err
		}
		return tx.Publish(ctx,
			lifecycle(o.JobID, &dispatchv1.OfferSent{OfferId: o.ID, JobId: o.JobID, SearchRound: o.Round, DriverId: o.DriverID,
				Attempt: o.Attempt, PickupEtaS: uint32(o.PickupETAS), Score: o.Score, HardCapAtMs: hardCap.UnixMilli(),
				AtMs: now.UnixMilli(), SinceRequestedMs: now.Sub(j.job.RequestedAt).Milliseconds()}),
			toDriverRaw(ctx, o.DriverID, "OfferCreated", o.Payload, now, hardCap))
	})
	switch {
	case apperr.ReasonOf(err) == ReasonDriverHasOffer:
		r.s.release(ctx, &o) // another region's owner got there first
		return false, nil
	case apperr.ReasonOf(err) == ReasonJobHasOffer:
		stale = true // an earlier owner of this region still runs
	case err != nil:
		r.s.release(ctx, &o)
		return false, err
	}
	if stale {
		r.s.release(ctx, &o)
		r.s.m.staleOwnership.Add(ctx, 1)
		return true, r.Touch(ctx, j.job.ID)
	}
	j.offered[c.DriverID] = true
	j.offer, j.attempt, j.retryAt = &o, o.Attempt, time.Time{}
	j.sinceRefresh++
	if o.Attempt == 1 {
		r.s.m.firstOffer.Record(ctx, now.Sub(j.job.RequestedAt).Seconds(), metric.WithAttributes(attribute.String("tier", j.job.Tier)))
	}
	r.s.outcome(ctx, "sent")
	slogInfo(ctx, "offer sent", &o, "attempt", o.Attempt, "pickup_eta_s", o.PickupETAS)
	return true, nil
}

// offerCreated is the offer as the driver's app shows it (DSP-FR-04): the pickup and
// destination as areas, never the exact points, before the driver accepts.
func (r *Region) offerCreated(j domain.Job, o domain.Offer, now time.Time) *devicev1.OfferCreated {
	pick, drop := geo.Area(j.Pickup, geo.ResPickupArea), geo.Area(j.Dropoff, geo.ResDropoffArea)
	surge := float64(j.SurgeX10) / 10
	if surge < 1 {
		surge = 1
	}
	return &devicev1.OfferCreated{OfferId: o.ID, TripId: j.ID, PickupLatE7: pick.LatE7, PickupLngE7: pick.LngE7,
		PickupEtaS: uint32(o.PickupETAS), EstEarningsSen: j.EstEarningsSen, HardCapAtMs: o.HardCapAt.UnixMilli(),
		CountdownS: uint32(r.s.params().Countdown.Seconds()), ServerTimeMs: now.UnixMilli(), Tier: j.Tier,
		PaymentIsCash: j.PaymentIsCash, DropoffAreaLatE7: drop.LatE7, DropoffAreaLngE7: drop.LngE7,
		TripDistanceM: uint32(max(j.DistanceM, 0)), TripDurationS: uint32(max(j.DurationS, 0)), SurgeMultiplier: surge,
		PickupAreaName: j.PickupAreaName, DropoffAreaName: j.DropoffAreaName}
}

// expire closes an offer whose time ran out (DSP-BR-03) and counts the driver's timeout;
// enough in a row and the driver is taken offline (DSP-BR-05).
func (r *Region) expire(ctx context.Context, j *run) {
	ctx, span := tracer.Start(ctx, "dispatch expire")
	defer span.End()
	var o *domain.Offer
	err := r.s.Store.Tx(ctx, func(tx Tx) error {
		var err error
		if o, err = tx.LockOffer(ctx, j.offer.ID); err != nil || o == nil {
			return err
		}
		now := r.s.now()
		if o.State != domain.OfferOffered || !now.After(r.s.params().Closes(o.ExpiresAt)) {
			o = nil // accepted, declined or extended meanwhile
			return nil
		}
		o.State, o.ClosedAt, o.Reason = domain.OfferExpired, now, ""
		if err := tx.UpdateOffer(ctx, *o); err != nil {
			return err
		}
		return tx.Publish(ctx,
			lifecycle(o.JobID, &dispatchv1.OfferExpired{OfferId: o.ID, JobId: o.JobID, SearchRound: o.Round, DriverId: o.DriverID,
				Delivered: !o.DeliveredAt.IsZero(), AtMs: now.UnixMilli()}),
			toDriver(ctx, o.DriverID, "OfferWithdrawn", &devicev1.OfferWithdrawn{OfferId: o.ID, Reason: domain.WithdrawExpired}, now, now.Add(time.Minute)))
	})
	if err != nil {
		slog.WarnContext(ctx, "expire failed", obs.TripID(j.job.ID), obs.Err(err))
		return
	}
	if o != nil {
		r.s.outcome(ctx, "expired")
		r.s.release(ctx, o)
		slogInfo(ctx, "offer expired", o, "delivered", !o.DeliveredAt.IsZero())
		r.timedOut(ctx, o)
	}
	if err := r.Touch(ctx, j.job.ID); err != nil {
		slog.WarnContext(ctx, "reload failed", obs.TripID(j.job.ID), obs.Err(err))
	}
}

func (r *Region) timedOut(ctx context.Context, o *domain.Offer) {
	n, err := r.s.Timeouts.Incr(ctx, o.DriverID)
	if err != nil {
		slogWarn(ctx, "timeout not counted", o, err)
		return
	}
	if n < r.s.params().TimeoutsToOffline {
		return
	}
	if err := r.s.Drivers.SetOffline(ctx, o.DriverID, ReasonConsecutiveTimeouts); err != nil {
		slogWarn(ctx, "auto-offline failed; next timeout retries", o, err)
		return
	}
	r.s.m.autoOffline.Add(ctx, 1)
	if err := r.s.Timeouts.Reset(ctx, o.DriverID); err != nil {
		slogWarn(ctx, "timeout counter not reset", o, err)
	}
	slogInfo(ctx, "driver set offline after consecutive timeouts", o, "timeouts", n)
}

// repair settles an offer left ACCEPTING because trip did not answer the accept (TSD
// §5.3): trip's record of the trip decides.
func (r *Region) repair(ctx context.Context, j *run) {
	ctx, span := tracer.Start(ctx, "dispatch repair")
	defer span.End()
	o := j.offer
	st, err := r.s.Trips.Status(ctx, o.JobID)
	if err != nil && apperr.KindOf(err) != apperr.NotFound {
		slogWarn(ctx, "accept repair: trip unavailable", o, err)
		j.repairAt = r.s.now().Add(r.s.params().RepairAccepting)
		return
	}
	r.s.m.repairs.Add(ctx, 1)
	if err == nil && st.DriverID == o.DriverID && st.Round == o.Round {
		err = r.s.confirm(ctx, o.ID)
		slogInfo(ctx, "accept repaired: trip has the driver", o)
	} else {
		err = r.s.abandon(ctx, o.ID, domain.WithdrawAcceptAbandoned)
		slogInfo(ctx, "accept repaired: trip does not have the driver", o)
	}
	if err != nil {
		slogWarn(ctx, "accept repair failed", o, err)
		j.repairAt = r.s.now().Add(r.s.params().RepairAccepting)
		return
	}
	j.repairAt = time.Time{}
	if err := r.Touch(ctx, j.job.ID); err != nil {
		slog.WarnContext(ctx, "reload failed", obs.TripID(j.job.ID), obs.Err(err))
	}
}

// noDriver ends a round nobody took in time (TRP-BR-08); trip moves the trip to
// NO_DRIVER_FOUND.
func (r *Region) noDriver(ctx context.Context, j *run) {
	ctx, span := tracer.Start(ctx, "dispatch no-driver")
	defer span.End()
	gave := false
	err := r.s.Store.Tx(ctx, func(tx Tx) error {
		cur, ok, err := tx.LockJob(ctx, j.job.ID)
		if err != nil || !ok || cur.Round != j.job.Round || cur.State != domain.JobSearching {
			return err
		}
		if o, err := tx.LockOpenOffer(ctx, j.job.ID); err != nil || o != nil {
			return err // an offer is still out: it decides first
		}
		cur.State, gave = domain.JobNoDriver, true
		if err := tx.UpdateJob(ctx, cur); err != nil {
			return err
		}
		return tx.Publish(ctx, lifecycle(cur.ID, &dispatchv1.NoDriverFound{JobId: cur.ID, SearchRound: cur.Round, AtMs: r.s.now().UnixMilli()}))
	})
	if err != nil {
		slog.WarnContext(ctx, "no-driver failed", obs.TripID(j.job.ID), obs.Err(err))
		return
	}
	if gave {
		r.s.outcome(ctx, "no_driver")
		slog.InfoContext(ctx, "no driver found", obs.TripID(j.job.ID), "search_round", j.job.Round,
			"offers", len(j.offered), "searches", j.searches)
	}
	if err := r.Touch(ctx, j.job.ID); err != nil {
		slog.WarnContext(ctx, "reload failed", obs.TripID(j.job.ID), obs.Err(err))
	}
}
