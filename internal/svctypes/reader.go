package svctypes

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/obs"
)

// SetName is the parameter set that holds the registry, in pricing (pricing's own sets are
// named after the service).
const SetName = "pricing.service_types"

// Reader keeps the latest registry a service has read, polling pricing every Every. It
// starts from Default, so a service starts even when pricing is down; a type added
// meanwhile is skipped until the next poll. Every pod polls: an activation event on a
// consumer group would reach only one of them.
type Reader struct {
	cur   atomic.Pointer[Registry]
	fetch func(context.Context) (Registry, error)
	Every time.Duration // 30 seconds when zero
}

// NewReader reads through fetch.
func NewReader(fetch func(context.Context) (Registry, error)) *Reader {
	r := &Reader{fetch: fetch}
	d := Default()
	r.cur.Store(&d)
	return r
}

// Static is a Reader that always returns reg (tests, and services that own the set).
func Static(reg Registry) *Reader {
	r := &Reader{}
	r.cur.Store(&reg)
	return r
}

// Get returns the current registry.
func (r *Reader) Get() Registry {
	if r == nil {
		return Default()
	}
	return *r.cur.Load()
}

// Refresh reads the registry now; on failure the last one stays.
func (r *Reader) Refresh(ctx context.Context) error {
	if r.fetch == nil {
		return nil
	}
	reg, err := r.fetch(ctx)
	if err != nil {
		return err
	}
	if err := reg.Validate(nil); err != nil {
		return err // never replace a good registry with a bad one
	}
	if old := r.cur.Load(); old.Version != reg.Version {
		slog.InfoContext(ctx, "service type registry loaded", "version_ref", reg.Version, "types", len(reg.Types))
	}
	r.cur.Store(&reg)
	return nil
}

// Run refreshes at start and then every Every until ctx ends.
func (r *Reader) Run(ctx context.Context) error {
	every := r.Every
	if every <= 0 {
		every = 30 * time.Second
	}
	for {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := r.Refresh(cctx); err != nil {
			slog.WarnContext(ctx, "service type registry not refreshed; keeping the last one", obs.Err(err))
		}
		cancel()
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

// FromPricing fetches the registry with pricing's GetServiceTypeRegistry.
func FromPricing(c pricingv1.PricingServiceClient) func(context.Context) (Registry, error) {
	return func(ctx context.Context) (Registry, error) {
		res, err := c.GetServiceTypeRegistry(ctx, &pricingv1.GetServiceTypeRegistryRequest{})
		if err != nil {
			return Registry{}, err
		}
		return FromProto(res), nil
	}
}

// FromProto converts pricing's answer.
func FromProto(res *pricingv1.GetServiceTypeRegistryResponse) Registry {
	reg := Registry{Families: res.GetFamilies(), Version: res.GetVersion()}
	for _, t := range res.GetTypes() {
		reg.Types = append(reg.Types, Type{ID: t.GetId(), Bit: int(t.GetBit()), Class: t.GetClass(), Family: t.GetFamily(),
			Retired: t.GetRetired()})
	}
	return reg
}

// ToProto is pricing's answer.
func ToProto(reg Registry) *pricingv1.GetServiceTypeRegistryResponse {
	out := &pricingv1.GetServiceTypeRegistryResponse{Families: reg.Families, Version: reg.Version}
	for _, t := range reg.Types {
		out.Types = append(out.Types, &pricingv1.RegisteredServiceType{Id: t.ID, Bit: int32(t.Bit), Class: t.Class,
			Family: t.Family, Retired: t.Retired})
	}
	return out
}
