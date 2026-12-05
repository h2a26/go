// Package grpcapi serves rh.maps.v1.MapsService (maps TSD §2) from the app layer.
package grpcapi

import (
	"context"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/services/maps/internal/app"
)

// Server implements mapsv1.MapsServiceServer.
type Server struct {
	mapsv1.UnimplementedMapsServiceServer
	App *app.Service
}

func (s *Server) Route(ctx context.Context, r *mapsv1.RouteRequest) (*mapsv1.RouteResponse, error) {
	return s.App.Route(ctx, r)
}

func (s *Server) Matrix(ctx context.Context, r *mapsv1.MatrixRequest) (*mapsv1.MatrixResponse, error) {
	return s.App.Matrix(ctx, r)
}

func (s *Server) MatchTrace(ctx context.Context, r *mapsv1.MatchTraceRequest) (*mapsv1.MatchTraceResponse, error) {
	return s.App.MatchTrace(ctx, r)
}

func (s *Server) LookupZones(ctx context.Context, r *mapsv1.LookupZonesRequest) (*mapsv1.LookupZonesResponse, error) {
	return s.App.LookupZones(ctx, r)
}

func (s *Server) ListCityCells(ctx context.Context, r *mapsv1.ListCityCellsRequest) (*mapsv1.ListCityCellsResponse, error) {
	return s.App.ListCityCells(ctx, r)
}
