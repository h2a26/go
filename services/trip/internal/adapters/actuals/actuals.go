// Package actuals is app.Actuals: a trip's GPS trace from location, map-matched by maps,
// as the actuals pricing finalises the fare from (trip TSD §5.3 step 2, maps TSD §5.4).
// Points are never logged: they are personal data (NFR §5).
package actuals

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc"

	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/app"
)

const (
	// TraceWait is how long location may wait for the final seq to arrive (its maximum).
	TraceWait = 5 * time.Second
	// MatchTimeout bounds maps.MatchTrace; a long trip is matched in chunks.
	MatchTimeout = 10 * time.Second
)

// Client implements app.Actuals.
type Client struct {
	Location locationv1.LocationServiceClient
	Maps     mapsv1.MapsServiceClient
}

var _ app.Actuals = Client{}

// New wraps connections from grpcx.Dial to location and maps.
func New(location, maps grpc.ClientConnInterface) Client {
	return Client{Location: locationv1.NewLocationServiceClient(location), Maps: mapsv1.NewMapsServiceClient(maps)}
}

// Actuals implements app.Actuals.
func (c Client) Actuals(ctx context.Context, tripID string, finalSeq int64, startedAt time.Time) (*pricingv1.Actuals, error) {
	tctx, cancel := context.WithTimeout(ctx, TraceWait+time.Second)
	tr, err := c.Location.GetTrace(tctx, &locationv1.GetTraceRequest{TripId: tripID, UntilSeq: uint64(max(finalSeq, 0)),
		WaitMs: int32(TraceWait / time.Millisecond)})
	cancel()
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	if finalSeq > 0 && !tr.GetComplete() {
		// The final ping never reached location: a short trace would undercharge.
		slog.WarnContext(ctx, "trace incomplete; fare stays upfront", obs.TripID(tripID),
			"high_seq", tr.GetHighSeq(), "final_seq", finalSeq)
		return nil, nil
	}
	// The trace starts at assignment; only the ride itself is billed.
	from := startedAt.UnixMilli()
	var pts []*mapsv1.TracePoint
	for _, p := range tr.GetPoints() {
		if p.GetAtMs() < from || (finalSeq > 0 && p.GetSeq() > uint64(finalSeq)) {
			continue
		}
		pts = append(pts, &mapsv1.TracePoint{Position: p.GetPosition(), AtMs: p.GetAtMs(), AccuracyM: p.GetAccuracyM()})
	}

	mctx, cancel := context.WithTimeout(ctx, MatchTimeout)
	defer cancel()
	m, err := c.Maps.MatchTrace(mctx, &mapsv1.MatchTraceRequest{TripId: tripID, Points: pts})
	if err != nil {
		err = grpcx.FromStatus(err)
		if k := apperr.KindOf(err); k == apperr.FailedPrecondition || k == apperr.Invalid {
			slog.InfoContext(ctx, "trace not matched; fare stays upfront", obs.TripID(tripID),
				"points", len(pts), "reason", apperr.ReasonOf(err))
			return nil, nil
		}
		return nil, err
	}
	out := &pricingv1.Actuals{MatchedDistanceM: m.GetMatchedDistanceM(), MatchedDurationS: m.GetMatchedDurationS(),
		MatchConfidence: m.GetConfidence(), TileVersion: m.GetVersions().GetTileVersion()}
	for _, t := range m.GetTolls() {
		out.Tolls = append(out.Tolls, &pricingv1.TollCrossing{EntryPlazaId: t.GetEntryPlazaId(), ExitPlazaId: t.GetExitPlazaId(), AtMs: t.GetAtMs()})
	}
	slog.InfoContext(ctx, "trace matched", obs.TripID(tripID), "points", len(pts), "matched_m", out.MatchedDistanceM,
		"raw_m", m.GetRawDistanceM(), "confidence", out.MatchConfidence, "tolls", len(out.Tolls))
	return out, nil
}
