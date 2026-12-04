package deviceapi

import (
	"context"
	"time"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/edge"
)

// Verifier checks access tokens (authn.Verifier).
type Verifier interface {
	Verify(ctx context.Context, token string, sensitive bool) (*authn.Claims, error)
}

// Edge is valkey-edge (edge.Store).
type Edge interface {
	Register(ctx context.Context, user string, c edge.Conn) (uint64, edge.Conn, error)
	Refresh(ctx context.Context, user string, epoch uint64) (bool, error)
	Unregister(ctx context.Context, user string, epoch uint64) error
	Inbox(ctx context.Context, user string, after uint64, now time.Time) ([]*devicev1.DeviceEnvelope, error)
	Last(ctx context.Context, user string, now time.Time) ([]*devicev1.DeviceEnvelope, error)
	RemoveInbox(ctx context.Context, user string, ids []string) ([]*devicev1.DeviceEnvelope, error)
}

// Pings produces location reports to location.driver.ping.v1 and waits for the broker. It
// returns how many of pings, from the first, are durable.
type Pings interface {
	Produce(ctx context.Context, pings []*locationv1.LocationPing) (int, error)
}

// Acks produces DeliveryAcked to device.delivery.acked.v1.
type Acks interface {
	DeliveryAcked(ctx context.Context, a *devicev1.DeliveryAcked) error
}

// Peers are the other gateway pods' internal API.
type Peers interface {
	Disconnect(ctx context.Context, pod, user string, epoch uint64) error
}

// Views answer Sync() (gateway TSD §3.6).
type Views interface {
	ActiveTrip(ctx context.Context, user string) (*devicev1.TripView, error)
	ActiveOffer(ctx context.Context, driver string) (*devicev1.ActiveOffer, error)
	Online(ctx context.Context, driver string) (bool, error)
}
