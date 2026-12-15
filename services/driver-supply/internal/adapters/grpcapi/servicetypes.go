package grpcapi

import (
	"context"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

func (s *Server) GetServiceTypes(ctx context.Context, r *supplyv1.GetServiceTypesRequest) (*supplyv1.GetServiceTypesResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	st, err := s.App.GetServiceTypes(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return serviceTypesMsg(st), nil
}

func (s *Server) SetServiceTypeOff(ctx context.Context, r *supplyv1.SetServiceTypeOffRequest) (*supplyv1.SetServiceTypeOffResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	st, err := s.App.SetServiceTypeOff(ctx, r.GetDriverId(), r.GetTier(), r.GetOff())
	if err != nil {
		return nil, err
	}
	return &supplyv1.SetServiceTypeOffResponse{ServiceTypes: serviceTypesMsg(st)}, nil
}

func serviceTypesMsg(st app.ServiceTypes) *supplyv1.GetServiceTypesResponse {
	out := &supplyv1.GetServiceTypesResponse{NextCheckAtMs: ms(st.NextCheckAt)}
	for _, h := range st.Rows {
		t := &supplyv1.DriverServiceType{Tier: h.Tier, Held: h.Held, SwitchedOff: h.SwitchedOff, CanSwitchOff: st.CanSwitchOff[h.Tier]}
		for _, f := range h.Failing {
			t.Failing = append(t.Failing, &supplyv1.RuleFailure{Rule: f.Rule, Needed: f.Needed, Actual: f.Actual})
		}
		out.Types = append(out.Types, t)
		out.RulesVersion = h.RulesVersion
	}
	return out
}

func (s *Server) SearchVehicleModels(ctx context.Context, r *supplyv1.SearchVehicleModelsRequest) (*supplyv1.SearchVehicleModelsResponse, error) {
	ms, err := s.App.SearchVehicleModels(ctx, r.GetQuery(), int(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &supplyv1.SearchVehicleModelsResponse{}
	for _, m := range ms {
		vm := &supplyv1.VehicleModel{ModelId: m.ID, Make: m.Make, Model: m.Model, Body: m.Body, HasPicture: m.HasPicture}
		for _, n := range m.SeatOptions {
			vm.SeatOptions = append(vm.SeatOptions, int32(n))
		}
		out.Models = append(out.Models, vm)
	}
	return out, nil
}

func (s *Server) ListColours(context.Context, *supplyv1.ListColoursRequest) (*supplyv1.ListColoursResponse, error) {
	return &supplyv1.ListColoursResponse{Colours: domain.Colours}, nil
}
