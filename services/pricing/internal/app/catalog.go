package app

import (
	"context"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// CatalogResult is a city's offered service types (SVC-FR-01, ADR-0020).
type CatalogResult struct {
	City    string
	Catalog domain.CityCatalog
	Version string
}

// GetCatalog returns the types a city offers, found by code or by a point inside it.
func (s *Service) GetCatalog(ctx context.Context, city string, at *geo.Point) (CatalogResult, error) {
	if city == "" {
		if at == nil {
			return CatalogResult{}, apperr.New(apperr.Invalid, "", "city or point is required")
		}
		zctx, cancel := context.WithTimeout(ctx, s.Budgets.Zones)
		zones, err := s.Maps.LookupZones(zctx, *at, *at)
		cancel()
		if err != nil {
			return CatalogResult{}, apperr.Wrap(apperr.Unavailable, "", err)
		}
		if !zones.InServiceArea {
			return CatalogResult{}, apperr.New(apperr.FailedPrecondition, ReasonOutOfServiceArea, "outside the service area")
		}
		city = zones.City
	}
	c, p := s.catalog(), s.params()
	fares, ok := p.City(city)
	if !ok {
		return CatalogResult{}, apperr.New(apperr.FailedPrecondition, ReasonOutOfServiceArea, "no service in "+city)
	}
	cc, ok := c.Offered(city, fares, s.ServiceTypes())
	if !ok {
		return CatalogResult{}, apperr.New(apperr.FailedPrecondition, ReasonOutOfServiceArea, "no service types in "+city)
	}
	return CatalogResult{City: city, Catalog: cc, Version: c.Version}, nil
}
