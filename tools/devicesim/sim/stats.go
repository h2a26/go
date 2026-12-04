package sim

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/h2a26/go/tools/internal/stats"
)

// Stats is shared by every device in a run.
type Stats struct {
	ConnectedH3, ConnectedH2 atomic.Int64 // devices currently holding a stream, by protocol
	Fallbacks                atomic.Int64 // HTTP/3 attempts that fell back to HTTP/2
	ConnectFailures          atomic.Int64
	StreamsLost              atomic.Int64
	DrainHints               atomic.Int64 // streams closed with a reconnect-after-ms hint
	Offers                   atomic.Int64
	OfferDuplicates          atomic.Int64
	OffersExpiredOnArrival   atomic.Int64
	OffersFromSync           atomic.Int64 // offers first seen through Sync after a reconnect
	Positions                atomic.Int64
	PingErrors               atomic.Int64
	PointsAcked              atomic.Int64
	MaxBufferedPoints        atomic.Int64
	Migrations               atomic.Int64
	MigrationsKept           atomic.Int64 // same connection and same pod after the switch
	MigrationsFailed         atomic.Int64
	Unauthenticated          atomic.Int64

	Connect       *stats.Histogram // first successful RPC after start, including fallback
	OfferDelivery *stats.Histogram // envelope server_time → received (needs synced clocks)
	Reconnect     *stats.Histogram // stream loss (+ hint) → Sync succeeds again
	PingRPC       *stats.Histogram
	AckRPC        *stats.Histogram
	SyncRPC       *stats.Histogram
}

func newStats() *Stats {
	return &Stats{Connect: stats.New(), OfferDelivery: stats.New(), Reconnect: stats.New(), PingRPC: stats.New(), AckRPC: stats.New(), SyncRPC: stats.New()}
}

func maxInto(a *atomic.Int64, v int64) {
	for {
		cur := a.Load()
		if v <= cur || a.CompareAndSwap(cur, v) {
			return
		}
	}
}

// Report is the JSON result of a run.
type Report struct {
	StartedAt time.Time                `json:"started_at"`
	Seconds   float64                  `json:"seconds"`
	Config    map[string]any           `json:"config"`
	Counters  map[string]int64         `json:"counters"`
	Latency   map[string]stats.Summary `json:"latency"`
}

func (s *Stats) counters() map[string]int64 {
	return map[string]int64{
		"connected_h3": s.ConnectedH3.Load(), "connected_h2": s.ConnectedH2.Load(), "fallbacks": s.Fallbacks.Load(),
		"connect_failures": s.ConnectFailures.Load(), "streams_lost": s.StreamsLost.Load(), "drain_hints": s.DrainHints.Load(),
		"offers": s.Offers.Load(), "offer_duplicates": s.OfferDuplicates.Load(), "offers_expired_on_arrival": s.OffersExpiredOnArrival.Load(),
		"offers_from_sync": s.OffersFromSync.Load(), "positions": s.Positions.Load(), "ping_errors": s.PingErrors.Load(),
		"points_acked": s.PointsAcked.Load(), "max_buffered_points": s.MaxBufferedPoints.Load(),
		"migrations": s.Migrations.Load(), "migrations_kept": s.MigrationsKept.Load(), "migrations_failed": s.MigrationsFailed.Load(),
		"unauthenticated": s.Unauthenticated.Load(),
	}
}

func (s *Stats) latencies() map[string]stats.Summary {
	return map[string]stats.Summary{
		"connect": s.Connect.Summarize(), "offer_delivery": s.OfferDelivery.Summarize(), "reconnect": s.Reconnect.Summarize(),
		"ping_rpc": s.PingRPC.Summarize(), "ack_rpc": s.AckRPC.Summarize(), "sync_rpc": s.SyncRPC.Summarize(),
	}
}

// Progress prints one line.
func (s *Stats) Progress(w io.Writer) {
	d := s.OfferDelivery.Summarize()
	fmt.Fprintf(w, "%s  conn h3=%d h2=%d  fallbacks=%d  offers=%d (p99 %.0f ms)  lost=%d  reconnect p99=%.0f ms  points=%d  ping err=%d  migr %d/%d\n",
		time.Now().Format("15:04:05"), s.ConnectedH3.Load(), s.ConnectedH2.Load(), s.Fallbacks.Load(), s.Offers.Load(), d.P99Ms,
		s.StreamsLost.Load(), s.Reconnect.Summarize().P99Ms, s.PointsAcked.Load(), s.PingErrors.Load(),
		s.MigrationsKept.Load(), s.Migrations.Load())
}
