// Package app holds pricing's use cases: quotes (TSD §5.1), claims (§5.3), surge (§5.4),
// final fares (§5.5), fees (§5.6) and the promo lifecycle.
package app

import (
	"context"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/svctypes"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// Deps are the service's collaborators.
type Deps struct {
	Maps   Maps
	Supply Supply
	Quotes Quotes
	Surges Surges
	Events SurgeEvents
	Promos Promos
	// PromoBlocks are trust-safety's BLOCK_PROMO flags (SAF-BR-05); nil blocks no one.
	PromoBlocks PromoBlocks
	// Vouchers are refund vouchers; VoucherCache is vch: on the quote path (TSD §3).
	Vouchers     Vouchers
	VoucherCache VoucherCache
	// CarryCache is carry: on the quote path (PAY-BR-13).
	CarryCache CarryCache
	Signer     Signer
	Keys       Keys
	Tolls      TollRates
	Clock      clock.Clock
	Params     domain.Params
	// ParamSet, when set, is the parameter store (ADR-0018); Params is then unused.
	ParamSet *params.Set[domain.Params]
	// ParamsVersion finds the parameter version a quote recorded, for FinalizeFare and
	// disputes (default: the in-code versions, domain.ParamsVersion).
	ParamsVersion func(context.Context, string) (domain.Params, error)
	Budgets       Budgets
	// Catalog is the service-type catalog (ADR-0020); CatalogSet, when set, is the
	// parameter store's. Empty means domain.DefaultCatalog.
	Catalog    domain.Catalog
	CatalogSet *params.Set[domain.Catalog]
	// Registry is the service type registry (ADR-0020 r2, SVC-P-11); RegistrySet, when
	// set, is the parameter store's. Empty means svctypes.Default.
	Registry    svctypes.Registry
	RegistrySet *params.Set[svctypes.Registry]
}

// Budgets are the latency budgets of CreateQuotes' dependencies (TSD §5.1).
type Budgets struct {
	Zones, Route, Supply, Promo time.Duration
}

// DefaultBudgets are the TSD's: zones 20 ms, route 120 ms, supply + matrix 120 ms.
func DefaultBudgets() Budgets {
	return Budgets{Zones: 20 * time.Millisecond, Route: 120 * time.Millisecond, Supply: 120 * time.Millisecond, Promo: 50 * time.Millisecond}
}

// Service implements the use cases.
type Service struct {
	Deps
	m metrics

	surgeMu sync.RWMutex
	surge   map[string]SurgeMap // city/tier → the latest map this pod has read

	campMu    sync.Mutex
	campaigns map[string]domain.Campaign // by code
	campAt    time.Time

	cellsMu sync.Mutex
	cells   map[string]cityCells
}

type cityCells struct {
	at         time.Time // when maps gave them
	cells      []string
	neighbours map[string][]string
}

type metrics struct {
	quoteLatency metric.Float64Histogram
	quotes       metric.Int64Counter
	etaFallback  metric.Int64Counter
	surgeCells   metric.Float64Histogram
	surgeAge     metric.Float64Gauge
	overBudget   metric.Int64Counter
	flags        metric.Int64Counter
	topup        metric.Int64Counter
	finalRatio   metric.Float64Histogram
	claims       metric.Int64Counter
}

// New returns a Service.
func New(d Deps) *Service {
	if d.Budgets == (Budgets{}) {
		d.Budgets = DefaultBudgets()
	}
	if d.ParamsVersion == nil {
		d.ParamsVersion = func(_ context.Context, v string) (domain.Params, error) { return domain.ParamsVersion(v) }
	}
	mt := otel.Meter("github.com/h2a26/go/services/pricing")
	s := &Service{Deps: d, surge: map[string]SurgeMap{}, cells: map[string]cityCells{}}
	s.m.quoteLatency, _ = mt.Float64Histogram("rh_pricing_quote_latency_seconds", metric.WithUnit("s"),
		metric.WithDescription("CreateQuotes inside pricing"),
		metric.WithExplicitBucketBoundaries(0.01, 0.025, 0.05, 0.1, 0.15, 0.2, 0.3, 0.5, 1))
	s.m.quotes, _ = mt.Int64Counter("rh_pricing_quotes_total", metric.WithDescription("Quotes given, by tier and range"))
	s.m.etaFallback, _ = mt.Int64Counter("rh_pricing_eta_fallback_total", metric.WithDescription("Quotes whose pickup ETA could not be read"))
	s.m.surgeCells, _ = mt.Float64Histogram("rh_pricing_surge_multiplier", metric.WithDescription("Multiplier per cell after each surge interval"),
		metric.WithExplicitBucketBoundaries(1.0, 1.1, 1.2, 1.4, 1.6, 1.8, 2.0, 2.5, 3))
	s.m.surgeAge, _ = mt.Float64Gauge("rh_pricing_surge_compute_age_seconds", metric.WithUnit("s"),
		metric.WithDescription("Age of the surge map quoting uses"))
	s.m.overBudget, _ = mt.Int64Counter("rh_pricing_promo_over_budget_total", metric.WithDescription("Redemptions recorded past the budget (degraded booking)"))
	s.m.flags, _ = mt.Int64Counter("rh_pricing_flag_total", metric.WithDescription("Final-fare flags"))
	s.m.topup, _ = mt.Int64Counter("rh_pricing_topup_minor_total", metric.WithDescription("Driver top-ups, sen"))
	s.m.finalRatio, _ = mt.Float64Histogram("rh_pricing_final_vs_quote_ratio", metric.WithDescription("Final rider total over the upfront total"),
		metric.WithExplicitBucketBoundaries(0.5, 0.7, 0.8, 0.9, 0.95, 1, 1.05, 1.1, 1.2, 1.5))
	s.m.claims, _ = mt.Int64Counter("rh_pricing_claims_total", metric.WithDescription("ClaimQuote outcomes"))
	return s
}

func (s *Service) now() time.Time { return s.Clock.Now() }

func kv(k, v string) metric.MeasurementOption { return metric.WithAttributes(attribute.String(k, v)) }

func kvs(attrs ...attribute.KeyValue) metric.MeasurementOption {
	return metric.WithAttributes(attrs...)
}

func cityTier(city, tier string) metric.MeasurementOption {
	return kvs(attribute.String("city", city), attribute.String("tier", tier))
}

// Campaign cache: active campaigns are reloaded every CampaignTTL, and on a code the cache
// does not hold once CampaignMissReload has passed since the last load.
const (
	CampaignTTL        = 30 * time.Second
	CampaignMissReload = 2 * time.Second
)

// campaign returns an active campaign by code from the cache; budgets are checked for real
// under the campaign's row lock when the quote is claimed.
func (s *Service) campaign(ctx context.Context, code string) (domain.Campaign, bool, error) {
	s.campMu.Lock()
	defer s.campMu.Unlock()
	c, ok := s.campaigns[code]
	age := s.now().Sub(s.campAt)
	// A code not in the cache reloads it, so a new campaign works at once; at most every
	// CampaignMissReload, so guessing codes costs one query per pod per interval.
	if s.campaigns == nil || age > CampaignTTL || (!ok && age > CampaignMissReload) {
		cs, err := s.Promos.Campaigns(ctx)
		if err != nil {
			return domain.Campaign{}, false, err
		}
		s.campaigns = map[string]domain.Campaign{}
		for _, c := range cs {
			s.campaigns[c.Code] = c
		}
		s.campAt = s.now()
		c, ok = s.campaigns[code]
	}
	return c, ok, nil
}

// ServiceTypes is the active service type registry.
func (s *Service) ServiceTypes() svctypes.Registry {
	if s.RegistrySet != nil {
		return s.RegistrySet.Value()
	}
	if s.Registry.Types == nil {
		return svctypes.Default()
	}
	return s.Registry
}

func (s *Service) catalog() domain.Catalog {
	if s.CatalogSet != nil {
		return s.CatalogSet.Value()
	}
	if s.Catalog.Cities == nil {
		return domain.DefaultCatalog()
	}
	return s.Catalog
}

// params is the active parameter set: the store's when there is one, else Params. Read
// it once per decision so the decision and the version it records agree.
func (s *Service) params() domain.Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}
