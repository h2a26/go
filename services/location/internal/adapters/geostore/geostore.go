// Package geostore is the location service's valkey-geo adapter (location TSD §3):
// driver state and positions through internal/driverstate, and the keys only location
// writes: drvtrip, traces, the reconcile queue, viewports and supply samples.
package geostore

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/services/location/internal/app"
	"github.com/h2a26/go/services/location/internal/domain"
)

var (
	//go:embed trace_append.lua
	traceAppendSrc string
	traceAppend    = valkey.NewLuaScript(traceAppendSrc)
)

// Store implements the app's Valkey ports.
type Store struct {
	Client valkey.Client
	// RecoStream is the reconcile queue key (default "reco:q"; tests use their own).
	RecoStream string
}

var (
	_ app.Index          = Store{}
	_ app.Trips          = Store{}
	_ app.Traces         = Store{}
	_ app.ReconcileQueue = Store{}
	_ app.Viewports      = Store{}
	_ app.SupplySamples  = Store{}
)

func (s Store) state() driverstate.Store { return driverstate.Store{Client: s.Client} }

func (s Store) stream() string {
	if s.RecoStream != "" {
		return s.RecoStream
	}
	return "reco:q"
}

// Keys (TSD §3). Braces put each key family member on its driver's or trip's slot.
func tripKey(driverID string) string { return "drvtrip:{" + driverID + "}" }
func traceKey(tripID string) string  { return "trace:{" + tripID + "}" }
func traceHi(tripID string) string   { return "trace:{" + tripID + "}:hi" }
func traceRound(tripID string) string {
	return "trace:{" + tripID + "}:round"
}
func traceChan(tripID string) string { return "trace-hi:{" + tripID + "}" }
func vpKey(cell8, tier string) string {
	return "vp8:{" + cell8 + "}:" + tier
}
func vpLock(cell8, tier string) string { return "vp8lock:{" + cell8 + "}:" + tier }

// SupplyKey is sup7:{cell7}:{minute}, minute in epoch minutes (pricing reads it).
func SupplyKey(cell7 string, minute time.Time) string {
	return "sup7:{" + cell7 + "}:" + strconv.FormatInt(minute.Unix()/60, 10)
}

// IndexPing implements app.Index.
func (s Store) IndexPing(ctx context.Context, p driverstate.Ping, l driverstate.PingLimits, prune bool) (driverstate.PingResult, error) {
	return s.state().IndexPing(ctx, p, l, prune)
}

// Positions implements app.Index.
func (s Store) Positions(ctx context.Context, ids []string) ([]driverstate.Position, error) {
	return s.state().Positions(ctx, ids)
}

// CAS implements app.Index.
func (s Store) CAS(ctx context.Context, id string, c driverstate.CAS) (driverstate.Result, error) {
	return s.state().CAS(ctx, id, c)
}

// Force implements app.Index.
func (s Store) Force(ctx context.Context, id string, ver int64, c driverstate.CAS) (driverstate.Result, error) {
	return s.state().Force(ctx, id, ver, c)
}

// SetAttrs implements app.Index.
func (s Store) SetAttrs(ctx context.Context, id string, a driverstate.Attrs) (bool, error) {
	return s.state().SetAttrs(ctx, id, a)
}

// CellMembers implements app.Index: one pipelined ZRANGE BYSCORE per cell; the client
// groups the commands by shard.
func (s Store) CellMembers(ctx context.Context, cells []string, since time.Time) ([][]string, error) {
	if len(cells) == 0 {
		return nil, nil
	}
	b := s.Client.B()
	cmds := make(valkey.Commands, len(cells))
	min := strconv.FormatInt(since.UnixMilli(), 10)
	for i, c := range cells {
		cmds[i] = b.Zrange().Key(driverstate.CellKey(c)).Min(min).Max("+inf").Byscore().Build()
	}
	out := make([][]string, len(cells))
	for i, r := range s.Client.DoMulti(ctx, cmds...) {
		ms, err := r.AsStrSlice()
		if err != nil && !valkey.IsValkeyNil(err) {
			return nil, fmt.Errorf("geostore: cell %s: %w", cells[i], err)
		}
		out[i] = ms
	}
	return out, nil
}

// ScanDrivers implements app.Index. SCAN runs on every node (cluster mode spreads the
// hashes over shards) and each batch is read in one pipeline.
func (s Store) ScanDrivers(ctx context.Context, fn func([]driverstate.Position) error) error {
	seen := map[string]bool{}
	for _, node := range s.Client.Nodes() {
		cursor := uint64(0)
		for {
			e, err := node.Do(ctx, node.B().Scan().Cursor(cursor).Match("drv:{*}").Count(1000).Type("hash").Build()).AsScanEntry()
			if err != nil {
				return fmt.Errorf("geostore: scan: %w", err)
			}
			var ids []string
			for _, k := range e.Elements {
				id := strings.TrimSuffix(strings.TrimPrefix(k, "drv:{"), "}")
				if id != k && !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			if len(ids) > 0 {
				ps, err := s.Positions(ctx, ids)
				if err != nil {
					return err
				}
				if err := fn(ps); err != nil {
					return err
				}
			}
			if cursor = e.Cursor; cursor == 0 {
				break
			}
		}
	}
	return nil
}

// DriverTrip implements app.Trips.
func (s Store) DriverTrip(ctx context.Context, driverID string) (domain.DriverTrip, error) {
	m, err := s.Client.Do(ctx, s.Client.B().Hgetall().Key(tripKey(driverID)).Build()).AsStrMap()
	if err != nil {
		return domain.DriverTrip{}, fmt.Errorf("geostore: drvtrip: %w", err)
	}
	fs, _ := strconv.ParseUint(m["final_seq"], 10, 64)
	round, _ := strconv.Atoi(m["round"])
	return domain.DriverTrip{TripID: m["trip_id"], RiderID: m["rider_id"], Phase: domain.Phase(m["phase"]), FinalSeq: fs, Round: round}, nil
}

// SetDriverTrip implements app.Trips.
func (s Store) SetDriverTrip(ctx context.Context, driverID string, t domain.DriverTrip, ttl time.Duration) error {
	k := tripKey(driverID)
	b := s.Client.B()
	for _, r := range s.Client.DoMulti(ctx,
		b.Hset().Key(k).FieldValue().FieldValue("trip_id", t.TripID).FieldValue("rider_id", t.RiderID).
			FieldValue("phase", string(t.Phase)).FieldValue("final_seq", strconv.FormatUint(t.FinalSeq, 10)).
			FieldValue("round", strconv.Itoa(t.Round)).Build(),
		b.Pexpire().Key(k).Milliseconds(ttl.Milliseconds()).Build()) {
		if err := r.Error(); err != nil {
			return fmt.Errorf("geostore: set drvtrip: %w", err)
		}
	}
	return nil
}

// DeleteDriverTrip implements app.Trips.
func (s Store) DeleteDriverTrip(ctx context.Context, driverID string) error {
	return s.Client.Do(ctx, s.Client.B().Del().Key(tripKey(driverID)).Build()).Error()
}

// DriversOnTrips implements app.Trips.
func (s Store) DriversOnTrips(ctx context.Context) ([]string, error) {
	var out []string
	for _, node := range s.Client.Nodes() {
		cursor := uint64(0)
		for {
			e, err := node.Do(ctx, node.B().Scan().Cursor(cursor).Match("drvtrip:{*}").Count(1000).Type("hash").Build()).AsScanEntry()
			if err != nil {
				return nil, fmt.Errorf("geostore: scan drvtrip: %w", err)
			}
			if len(e.Elements) > 0 {
				cmds := make(valkey.Commands, len(e.Elements))
				for i, k := range e.Elements {
					cmds[i] = s.Client.B().Hget().Key(k).Field("phase").Build()
				}
				for i, r := range s.Client.DoMulti(ctx, cmds...) {
					ph, err := r.ToString()
					if err != nil && !valkey.IsValkeyNil(err) {
						return nil, err
					}
					if domain.Phase(ph).Active() {
						out = append(out, strings.TrimSuffix(strings.TrimPrefix(e.Elements[i], "drvtrip:{"), "}"))
					}
				}
			}
			if cursor = e.Cursor; cursor == 0 {
				break
			}
		}
	}
	return out, nil
}

// AppendTrace implements app.Traces. A new high seq is announced on the trip's sharded
// channel for WaitTraceHigh.
func (s Store) AppendTrace(ctx context.Context, tripID string, p domain.TracePoint, ttl time.Duration) (uint64, bool, error) {
	vals, err := traceAppend.Exec(ctx, s.Client, []string{traceKey(tripID), traceHi(tripID), traceRound(tripID)},
		[]string{p.Encode(), strconv.FormatUint(p.Seq, 10), strconv.FormatInt(ttl.Milliseconds(), 10), strconv.Itoa(p.Round)}).ToArray()
	if err != nil {
		return 0, false, fmt.Errorf("geostore: trace append: %w", err)
	}
	if len(vals) != 2 {
		return 0, false, fmt.Errorf("geostore: trace append returned %d values", len(vals))
	}
	hi, _ := vals[0].AsInt64()
	n, _ := vals[1].AsInt64()
	if n == 1 {
		if err := s.Client.Do(ctx, s.Client.B().Spublish().Channel(traceChan(tripID)).Message(strconv.FormatInt(hi, 10)).Build()).Error(); err != nil {
			return uint64(hi), true, fmt.Errorf("geostore: trace publish: %w", err)
		}
	}
	return uint64(hi), n == 1, nil
}

// Trace implements app.Traces; the points come back in arrival order.
func (s Store) Trace(ctx context.Context, tripID string) ([]domain.TracePoint, uint64, error) {
	b := s.Client.B()
	rs := s.Client.DoMulti(ctx, b.Lrange().Key(traceKey(tripID)).Start(0).Stop(-1).Build(), b.Get().Key(traceHi(tripID)).Build())
	raw, err := rs[0].AsStrSlice()
	if err != nil && !valkey.IsValkeyNil(err) {
		return nil, 0, fmt.Errorf("geostore: trace: %w", err)
	}
	hi, err := highSeq(rs[1])
	if err != nil {
		return nil, 0, err
	}
	pts := make([]domain.TracePoint, 0, len(raw))
	for _, r := range raw {
		p, err := domain.DecodeTracePoint(r)
		if err != nil {
			return nil, 0, fmt.Errorf("geostore: %w", err)
		}
		pts = append(pts, p)
	}
	return pts, hi, nil
}

func highSeq(r valkey.ValkeyResult) (uint64, error) {
	v, err := r.ToString()
	if valkey.IsValkeyNil(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("geostore: trace hi: %w", err)
	}
	return strconv.ParseUint(v, 10, 64)
}

// WaitTraceHigh implements app.Traces: it subscribes to the trip's channel, then reads
// the high seq, so a point recorded in between is not missed; it also re-reads every
// 250 ms in case a message is lost.
func (s Store) WaitTraceHigh(ctx context.Context, tripID string, until uint64) (uint64, error) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bumps := make(chan struct{}, 1)
	go func() {
		_ = s.Client.Receive(sctx, s.Client.B().Ssubscribe().Channel(traceChan(tripID)).Build(), func(valkey.PubSubMessage) {
			select {
			case bumps <- struct{}{}:
			default:
			}
		})
	}()
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		hi, err := highSeq(s.Client.Do(ctx, s.Client.B().Get().Key(traceHi(tripID)).Build()))
		if err != nil || hi >= until {
			return hi, err
		}
		select {
		case <-ctx.Done():
			return hi, ctx.Err()
		case <-bumps:
		case <-t.C:
		}
	}
}

// ExpireTrace implements app.Traces.
func (s Store) ExpireTrace(ctx context.Context, tripID string, ttl time.Duration) error {
	b := s.Client.B()
	for _, r := range s.Client.DoMulti(ctx, b.Pexpire().Key(traceKey(tripID)).Milliseconds(ttl.Milliseconds()).Build(),
		b.Pexpire().Key(traceHi(tripID)).Milliseconds(ttl.Milliseconds()).Build(),
		b.Pexpire().Key(traceRound(tripID)).Milliseconds(ttl.Milliseconds()).Build()) {
		if err := r.Error(); err != nil {
			return err
		}
	}
	return nil
}

// Viewport implements app.Viewports.
func (s Store) Viewport(ctx context.Context, cell8, tier string) ([]byte, bool, error) {
	b, err := s.Client.Do(ctx, s.Client.B().Get().Key(vpKey(cell8, tier)).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// LockViewport implements app.Viewports.
func (s Store) LockViewport(ctx context.Context, cell8, tier string, ttl time.Duration) (bool, error) {
	err := s.Client.Do(ctx, s.Client.B().Set().Key(vpLock(cell8, tier)).Value("1").Nx().PxMilliseconds(ttl.Milliseconds()).Build()).Error()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return err == nil, err
}

// StoreViewport implements app.Viewports.
func (s Store) StoreViewport(ctx context.Context, cell8, tier string, snap []byte, ttl time.Duration) error {
	return s.Client.Do(ctx, s.Client.B().Set().Key(vpKey(cell8, tier)).Value(valkey.BinaryString(snap)).PxMilliseconds(ttl.Milliseconds()).Build()).Error()
}

// WriteSupply implements app.SupplySamples: each cell's hash holds one count per tier;
// a later sample in the same minute replaces the earlier one.
func (s Store) WriteSupply(ctx context.Context, minute time.Time, counts map[string]map[string]int, ttl time.Duration) error {
	b := s.Client.B()
	var cmds valkey.Commands
	for cell, tiers := range counts {
		if len(tiers) == 0 {
			continue
		}
		k := SupplyKey(cell, minute)
		fv := b.Hset().Key(k).FieldValue()
		for t, n := range tiers {
			fv = fv.FieldValue(t, strconv.Itoa(n))
		}
		cmds = append(cmds, fv.Build(), b.Pexpire().Key(k).Milliseconds(ttl.Milliseconds()).Build())
	}
	for _, r := range s.Client.DoMulti(ctx, cmds...) {
		if err := r.Error(); err != nil {
			return fmt.Errorf("geostore: supply: %w", err)
		}
	}
	return nil
}
