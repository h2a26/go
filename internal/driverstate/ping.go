package driverstate

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"
)

var (
	//go:embed ping_update.lua
	pingUpdateSrc string
	//go:embed state_force.lua
	stateForceSrc string

	pingUpdate = valkey.NewLuaScript(pingUpdateSrc)
	stateForce = valkey.NewLuaScript(stateForceSrc)
)

// CellKey is the res-9 cell set: driver_id → last-seen epoch ms (ADR-0004). It is a
// hint; drv:{id} is the truth, so readers check the hash's cell9.
func CellKey(cell9 string) string { return "c9:{" + cell9 + "}" }

// Ping is one point for ping_update.lua. Cell9 is computed by the caller (H3).
type Ping struct {
	DriverID   string
	DeviceID   string
	Seq        uint64
	LatE7      int32
	LngE7      int32
	AccuracyM  uint32
	HeadingDeg uint32
	SpeedDmps  uint32
	// Received is the gateway receive time; Recorded the device time (zero if unknown).
	Received time.Time
	Recorded time.Time
	Cell9    string
	Mock     bool
}

// PingStatus is what ping_update.lua did.
type PingStatus string

// Statuses.
const (
	PingStale PingStatus = "stale" // seq not newer: the live index never moves backwards
	PingOK    PingStatus = "ok"
	PingNew   PingStatus = "new" // hash was missing: state unknown until reconciled
)

// PingResult is the outcome of IndexPing.
type PingResult struct {
	Status  PingStatus
	OldCell string
	// Suspect is "mock" or "speed" when the point flagged the driver; "" otherwise.
	Suspect string
}

// PingLimits are the indexer's parameters.
type PingLimits struct {
	TTL         time.Duration // drv:{id}, refreshed per ping (60 s)
	CellTTL     time.Duration // c9:{cell} (120 s)
	MaxSpeedMps float64       // faster jumps are suspect (200 km/h)
	SuspectHold time.Duration // how long a suspect driver stays out of Nearby
}

// DefaultPingLimits are the TSD's values.
func DefaultPingLimits() PingLimits {
	return PingLimits{TTL: 60 * time.Second, CellTTL: 120 * time.Second, MaxSpeedMps: 200 / 3.6, SuspectHold: 10 * time.Minute}
}

// IndexPing runs ping_update.lua on drv:{id}, then moves the driver between cell sets:
// ZADD to the new cell and, when the cell changed, ZREM from the old one. The two sets
// are on different slots, so this is not atomic; readers validate against the hash.
// prune also drops members older than CellTTL from the new cell's set.
func (s Store) IndexPing(ctx context.Context, p Ping, l PingLimits, prune bool) (PingResult, error) {
	rts := int64(0)
	if !p.Recorded.IsZero() {
		rts = p.Recorded.UnixMilli()
	}
	mock := "0"
	if p.Mock {
		mock = "1"
	}
	ts := p.Received.UnixMilli()
	vals, err := pingUpdate.Exec(ctx, s.Client, []string{Key(p.DriverID)}, []string{
		strconv.FormatUint(p.Seq, 10), p.DeviceID,
		strconv.FormatInt(int64(p.LatE7), 10), strconv.FormatInt(int64(p.LngE7), 10),
		strconv.FormatUint(uint64(p.AccuracyM), 10), strconv.FormatUint(uint64(p.HeadingDeg), 10), strconv.FormatUint(uint64(p.SpeedDmps), 10),
		strconv.FormatInt(ts, 10), strconv.FormatInt(rts, 10), p.Cell9,
		strconv.FormatInt(l.TTL.Milliseconds(), 10), mock,
		strconv.FormatFloat(l.MaxSpeedMps, 'f', 3, 64), strconv.FormatInt(l.SuspectHold.Milliseconds(), 10),
	}).ToArray()
	if err != nil {
		return PingResult{}, fmt.Errorf("driverstate: ping: %w", err)
	}
	if len(vals) != 3 {
		return PingResult{}, fmt.Errorf("driverstate: ping returned %d values", len(vals))
	}
	var r PingResult
	st, _ := vals[0].ToString()
	r.Status = PingStatus(st)
	r.OldCell, _ = vals[1].ToString()
	r.Suspect, _ = vals[2].ToString()
	if r.Status == PingStale {
		return r, nil
	}
	b := s.Client.B()
	nk := CellKey(p.Cell9)
	cmds := valkey.Commands{
		b.Zadd().Key(nk).ScoreMember().ScoreMember(float64(ts), p.DriverID).Build(),
		b.Pexpire().Key(nk).Milliseconds(l.CellTTL.Milliseconds()).Build(),
	}
	if r.OldCell != "" && r.OldCell != p.Cell9 {
		cmds = append(cmds, b.Zrem().Key(CellKey(r.OldCell)).Member(p.DriverID).Build())
	}
	if prune {
		cmds = append(cmds, b.Zremrangebyscore().Key(nk).Min("-inf").Max("("+strconv.FormatInt(ts-l.CellTTL.Milliseconds(), 10)).Build())
	}
	for _, res := range s.Client.DoMulti(ctx, cmds...) {
		if err := res.Error(); err != nil {
			return r, fmt.Errorf("driverstate: cell index: %w", err)
		}
	}
	return r, nil
}

// Force runs state_force.lua: set state if state_ver still equals ver (the reconciler's
// write, location TSD §5.5). CreateTTL, HonourPendingOffline and Attrs mean what they
// do in CAS; From is ignored.
func (s Store) Force(ctx context.Context, driverID string, ver int64, c CAS) (Result, error) {
	honour := "0"
	if c.HonourPendingOffline {
		honour = "1"
	}
	args := append([]string{string(c.To), strconv.FormatInt(ver, 10), strconv.FormatInt(c.CreateTTL.Milliseconds(), 10), honour}, c.Attrs.args()...)
	vals, err := stateForce.Exec(ctx, s.Client, []string{Key(driverID)}, args).ToArray()
	if err != nil {
		return Result{}, fmt.Errorf("driverstate: force: %w", err)
	}
	if len(vals) != 3 {
		return Result{}, fmt.Errorf("driverstate: force returned %d values", len(vals))
	}
	ok, _ := vals[0].AsInt64()
	st, _ := vals[1].ToString()
	v, _ := vals[2].AsInt64()
	return Result{OK: ok == 1, State: State(st), Ver: v}, nil
}

// Position is the indexer's part of drv:{id}, with the fields Nearby filters on.
type Position struct {
	DriverID     string
	LatE7, LngE7 int32
	AccuracyM    uint32
	HeadingDeg   uint32
	SpeedDmps    uint32
	At           time.Time // gateway receive time; zero when the hash has no position
	Seq          uint64
	Cell9        string
	SuspectUntil time.Time
	State        State
	Ver          int64
	TierMask     uint32
	CashOK       bool
	StateAt      time.Time // when the state last changed; zero if never recorded
}

// HasPosition reports whether a ping has been indexed.
func (p Position) HasPosition() bool { return !p.At.IsZero() }

var posFields = []string{"lat", "lng", "acc", "hdg", "spd", "ts", "seq", "cell9", "suspect_until", "state", "state_ver", "tier_mask", "cash_ok",
	"state_at", "offer_until"}

// Positions reads drivers' positions and state in one pipelined round trip; a driver
// with no hash comes back with State Missing.
func (s Store) Positions(ctx context.Context, driverIDs []string) ([]Position, error) {
	if len(driverIDs) == 0 {
		return nil, nil
	}
	cmds := make(valkey.Commands, len(driverIDs))
	for i, id := range driverIDs {
		cmds[i] = s.Client.B().Hmget().Key(Key(id)).Field(posFields...).Build()
	}
	out := make([]Position, len(driverIDs))
	for i, r := range s.Client.DoMulti(ctx, cmds...) {
		vals, err := r.ToArray()
		if err != nil {
			return nil, fmt.Errorf("driverstate: read %s: %w", driverIDs[i], err)
		}
		f := make([]string, len(vals))
		for j, v := range vals {
			f[j], _ = v.ToString()
		}
		out[i] = parsePosition(driverIDs[i], f)
	}
	return out, nil
}

func parsePosition(id string, f []string) Position {
	i64 := func(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
	p := Position{DriverID: id, LatE7: int32(i64(f[0])), LngE7: int32(i64(f[1])), AccuracyM: uint32(i64(f[2])),
		HeadingDeg: uint32(i64(f[3])), SpeedDmps: uint32(i64(f[4])), Seq: uint64(i64(f[6])), Cell9: f[7],
		State: State(f[9]), Ver: i64(f[10]), TierMask: uint32(i64(f[11])), CashOK: f[12] == "1"}
	if ms := i64(f[5]); ms > 0 && f[0] != "" {
		p.At = time.UnixMilli(ms)
	}
	if ms := i64(f[8]); ms > 0 {
		p.SuspectUntil = time.UnixMilli(ms)
	}
	if p.State == Missing && (f[5] != "" || f[10] != "") {
		p.State = Unknown // hash without a state field
	}
	p.StateAt = msTime(f[13])
	p.State = effective(p.State, i64(f[14]), time.Now())
	return p
}
