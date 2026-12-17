package events

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/integrity"
)

// Integrity is ts-integrity (TSD §13.10): mock pings and impossible speed per driver.
type Integrity struct {
	Svc   *app.Service
	Watch *integrity.Watch
	Now   func() time.Time
}

// Assigned forgets the drivers on a rebalance.
func (i *Integrity) Assigned(context.Context, map[string][]int32) { i.Watch.Reset() }

// Handle is the consumer's handler.
func (i *Integrity) Handle(ctx context.Context, r *kgo.Record) error {
	if kafkax.Header(r, kafkax.HeaderType) != locationPing {
		return nil
	}
	var m locationv1.LocationPing
	if err := decode(r, &m); err != nil {
		return err
	}
	pt := m.GetPoint()
	p := integrity.Point{Seq: pt.GetSeq(), P: geo.FromE7(pt.GetLatE7(), pt.GetLngE7()), AccM: float64(pt.GetAccuracyM()),
		Mock: pt.GetIsMock()}
	if ms := pt.GetRecordedAtMs(); ms > 0 {
		p.At = time.UnixMilli(ms)
	}
	now, driverID := i.Now(), m.GetDriverId()
	sig := i.Watch.Ping(driverID, p, i.Svc.RiskRules(), now)
	if sig.Mock {
		if err := i.Svc.MockLocation(ctx, driverID); err != nil {
			return err
		}
	}
	if sig.Speed {
		if err := i.Svc.ImpossibleSpeed(ctx, driverID); err != nil {
			return err
		}
	}
	i.Watch.Done(driverID, sig, now)
	return nil
}
