// Package valkey holds dispatch's state in valkey-geo: the driver's offered lock, the
// compare-and-set every state writer uses (ADR-0009 L1), and the consecutive-timeout
// counter (DSP-BR-05).
package valkey

import (
	"context"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/services/dispatch/internal/app"
)

// TimeoutsTTL forgets a timeout streak after a quiet day.
const TimeoutsTTL = 24 * time.Hour

// Locks is app.Locks on driverstate.
type Locks struct{ States driverstate.Store }

var _ app.Locks = Locks{}

// Lock implements app.Locks: available → offered if the driver is still at ver. A lapsed
// offered lock (its dispatcher gone) counts as available.
func (l Locks) Lock(ctx context.Context, driverID string, ver int64, ttl time.Duration) (int64, bool, error) {
	r, err := l.States.CAS(ctx, driverID, driverstate.CAS{From: []driverstate.State{driverstate.Available},
		To: driverstate.Offered, Ver: ver, OfferTTL: ttl})
	if err != nil || !r.OK {
		return 0, false, err
	}
	return r.Ver, true, nil
}

// Release implements app.Locks: offered → available (offline when the driver asked to go
// offline meanwhile), only if nothing changed the state since the lock.
func (l Locks) Release(ctx context.Context, driverID string, lockVer int64) error {
	_, err := l.States.CAS(ctx, driverID, driverstate.CAS{From: []driverstate.State{driverstate.Offered, driverstate.Available},
		To: driverstate.Available, Ver: lockVer, HonourPendingOffline: true})
	return err
}

// Timeouts is app.Timeouts: dsp:to:{driver}, in the driver's slot.
type Timeouts struct{ Client valkey.Client }

var _ app.Timeouts = Timeouts{}

func timeoutsKey(driverID string) string { return "dsp:to:{" + driverID + "}" }

// Incr implements app.Timeouts.
func (t Timeouts) Incr(ctx context.Context, driverID string) (int, error) {
	k := timeoutsKey(driverID)
	res := t.Client.DoMulti(ctx,
		t.Client.B().Incr().Key(k).Build(),
		t.Client.B().Pexpire().Key(k).Milliseconds(TimeoutsTTL.Milliseconds()).Build())
	n, err := res[0].AsInt64()
	if err != nil {
		return 0, err
	}
	return int(n), res[1].Error()
}

// Reset implements app.Timeouts.
func (t Timeouts) Reset(ctx context.Context, driverID string) error {
	return t.Client.Do(ctx, t.Client.B().Del().Key(timeoutsKey(driverID)).Build()).Error()
}
