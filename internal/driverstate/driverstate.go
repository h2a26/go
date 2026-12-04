// Package driverstate is the only way to change a driver's operational state in
// valkey-geo (ADR-0004, context map §2, location TSD §3). drv:{id} has several writers
// (driver-supply, dispatch, location), so every state change is a compare-and-set on
// state_ver in Lua; driver-supply's attributes go through set_attrs. Position fields are
// the location indexer's and are only read here.
package driverstate

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"
)

// State is a driver's operational state.
type State string

// States (ADR-0004). Missing is reported for a driver with no hash.
const (
	Missing       State = ""
	Unknown       State = "unknown" // hash created by a ping, waiting for reconciliation
	Offline       State = "offline"
	Available     State = "available"
	Offered       State = "offered"
	EnRoutePickup State = "en_route_pickup"
	Arrived       State = "arrived"
	OnTrip        State = "on_trip"
)

// Busy reports whether the driver has an offer or a trip, so going offline must wait.
func (s State) Busy() bool { return s == Offered || s == EnRoutePickup || s == Arrived || s == OnTrip }

// Key is the driver's hash; the braces keep it on one cluster slot.
func Key(driverID string) string { return "drv:{" + driverID + "}" }

var (
	//go:embed state_cas.lua
	stateCASSrc string
	//go:embed set_attrs.lua
	setAttrsSrc string

	stateCAS = valkey.NewLuaScript(stateCASSrc)
	setAttrs = valkey.NewLuaScript(setAttrsSrc)
)

// Attrs are driver-supply's attributes; nil fields are left unchanged.
type Attrs struct {
	TierMask       *uint32
	CashOK         *bool
	PendingOffline *bool
}

func (a Attrs) args() []string {
	var out []string
	if a.TierMask != nil {
		out = append(out, "tier_mask", strconv.FormatUint(uint64(*a.TierMask), 10))
	}
	if a.CashOK != nil {
		out = append(out, "cash_ok", bit(*a.CashOK))
	}
	if a.PendingOffline != nil {
		out = append(out, "pending_offline", bit(*a.PendingOffline))
	}
	return out
}

func bit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// CAS describes one compare-and-set.
type CAS struct {
	From []State
	To   State
	// Ver, when not 0, must equal the current state_ver.
	Ver int64
	// CreateTTL, when set, creates a missing hash as if offline (driver-supply going
	// online before the first ping); the location indexer's pings keep it alive.
	CreateTTL time.Duration
	// HonourPendingOffline makes a move to available go offline when the driver asked to.
	HonourPendingOffline bool
	// OfferTTL, with To Offered, bounds the offer lock: past it the driver counts as
	// available again, so a dispatcher that died cannot strand them (ADR-0004, 25 s).
	OfferTTL time.Duration
	Attrs    Attrs
}

// Result is a CAS outcome: on a miss, the state and version found.
type Result struct {
	OK    bool
	State State
	Ver   int64
}

// Store reads and writes drv:{id}.
type Store struct{ Client valkey.Client }

// CAS runs state_cas.lua.
func (s Store) CAS(ctx context.Context, driverID string, c CAS) (Result, error) {
	from := make([]string, len(c.From))
	for i, f := range c.From {
		from[i] = string(f)
	}
	ver := ""
	if c.Ver != 0 {
		ver = strconv.FormatInt(c.Ver, 10)
	}
	honour := "0"
	if c.HonourPendingOffline {
		honour = "1"
	}
	args := append([]string{strings.Join(from, ","), string(c.To), ver, strconv.FormatInt(c.CreateTTL.Milliseconds(), 10), honour,
		strconv.FormatInt(c.OfferTTL.Milliseconds(), 10)}, c.Attrs.args()...)
	vals, err := stateCAS.Exec(ctx, s.Client, []string{Key(driverID)}, args).ToArray()
	if err != nil {
		return Result{}, fmt.Errorf("driverstate: cas: %w", err)
	}
	if len(vals) != 3 {
		return Result{}, fmt.Errorf("driverstate: cas returned %d values", len(vals))
	}
	ok, _ := vals[0].AsInt64()
	st, _ := vals[1].ToString()
	v, _ := vals[2].AsInt64()
	return Result{OK: ok == 1, State: State(st), Ver: v}, nil
}

// SetAttrs runs set_attrs.lua; false when the driver has no hash.
func (s Store) SetAttrs(ctx context.Context, driverID string, a Attrs) (bool, error) {
	args := a.args()
	if len(args) == 0 {
		return true, nil
	}
	n, err := setAttrs.Exec(ctx, s.Client, []string{Key(driverID)}, args).AsInt64()
	if err != nil {
		return false, fmt.Errorf("driverstate: set attrs: %w", err)
	}
	return n == 1, nil
}

// Snapshot is the part of drv:{id} the state writers read.
type Snapshot struct {
	DriverID       string
	State          State
	Ver            int64
	LastPing       time.Time // zero before the first ping
	TierMask       uint32
	CashOK         bool
	PendingOffline bool
	StateAt        time.Time // when the state last changed; zero if never recorded
}

var fields = []string{"state", "state_ver", "ts", "tier_mask", "cash_ok", "pending_offline", "state_at", "offer_until"}

// effective is the state as writers see it: an offered lock past offer_until is available
// (state_cas.lua applies the same rule with the server's clock).
func effective(s State, offerUntilMs int64, now time.Time) State {
	if s == Offered && offerUntilMs > 0 && now.UnixMilli() > offerUntilMs {
		return Available
	}
	return s
}

func msTime(s string) time.Time {
	if ms, _ := strconv.ParseInt(s, 10, 64); ms > 0 {
		return time.UnixMilli(ms)
	}
	return time.Time{}
}

// Get reads one driver.
func (s Store) Get(ctx context.Context, driverID string) (Snapshot, error) {
	ss, err := s.GetMany(ctx, []string{driverID})
	if err != nil {
		return Snapshot{}, err
	}
	return ss[0], nil
}

// GetMany reads drivers in one pipelined round trip (the no-signal sweeper reads ~50k).
func (s Store) GetMany(ctx context.Context, driverIDs []string) ([]Snapshot, error) {
	cmds := make(valkey.Commands, len(driverIDs))
	for i, id := range driverIDs {
		cmds[i] = s.Client.B().Hmget().Key(Key(id)).Field(fields...).Build()
	}
	out := make([]Snapshot, len(driverIDs))
	for i, r := range s.Client.DoMulti(ctx, cmds...) {
		vals, err := r.ToArray()
		if err != nil {
			return nil, fmt.Errorf("driverstate: read %s: %w", driverIDs[i], err)
		}
		str := make([]string, len(vals))
		for j, v := range vals {
			str[j], _ = v.ToString() // nil → ""
		}
		snap := Snapshot{DriverID: driverIDs[i], State: State(str[0]), CashOK: str[4] == "1", PendingOffline: str[5] == "1"}
		snap.Ver, _ = strconv.ParseInt(str[1], 10, 64)
		if ms, _ := strconv.ParseInt(str[2], 10, 64); ms > 0 {
			snap.LastPing = time.UnixMilli(ms)
		}
		m, _ := strconv.ParseUint(str[3], 10, 32)
		snap.TierMask = uint32(m)
		snap.StateAt = msTime(str[6])
		until, _ := strconv.ParseInt(str[7], 10, 64)
		snap.State = effective(snap.State, until, time.Now())
		out[i] = snap
	}
	return out, nil
}
