// Package clients calls trip and driver-supply for the state reconciler (TSD §5.5).
package clients

import (
	"context"

	"google.golang.org/grpc"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/location/internal/app"
)

// Trip is app.TripService over gRPC.
type Trip struct{ C tripv1.TripServiceClient }

var _ app.TripService = Trip{}

// NewTrip wraps a connection from grpcx.Dial.
func NewTrip(conn grpc.ClientConnInterface) Trip { return Trip{tripv1.NewTripServiceClient(conn)} }

// ActiveTrip implements app.TripService: GetActiveAssignment, then GetTrip for its state.
func (c Trip) ActiveTrip(ctx context.Context, driverID string) (app.ActiveTrip, error) {
	a, err := c.C.GetActiveAssignment(ctx, &tripv1.GetActiveAssignmentRequest{DriverId: driverID})
	if err != nil {
		return app.ActiveTrip{}, grpcx.FromStatus(err)
	}
	if a.GetTripId() == "" {
		return app.ActiveTrip{}, nil
	}
	t, err := c.C.GetTrip(ctx, &tripv1.GetTripRequest{TripId: a.GetTripId()})
	if err != nil {
		return app.ActiveTrip{}, grpcx.FromStatus(err)
	}
	return app.ActiveTrip{TripID: a.GetTripId(), RiderID: t.GetTrip().GetRiderId(), State: t.GetTrip().GetState(),
		Round: int(t.GetTrip().GetSearchRound())}, nil
}

// Supply is app.SupplyService over gRPC.
type Supply struct {
	C supplyv1.DriverSupplyServiceClient
}

var _ app.SupplyService = Supply{}

// NewSupply wraps a connection from grpcx.Dial.
func NewSupply(conn grpc.ClientConnInterface) Supply {
	return Supply{supplyv1.NewDriverSupplyServiceClient(conn)}
}

// OnlineStatus implements app.SupplyService.
func (c Supply) OnlineStatus(ctx context.Context, driverID string) (app.SupplyStatus, error) {
	r, err := c.C.GetOnlineStatus(ctx, &supplyv1.GetOnlineStatusRequest{DriverId: driverID})
	if err != nil {
		return app.SupplyStatus{}, grpcx.FromStatus(err)
	}
	return app.SupplyStatus{Online: r.GetOnline(), TierMask: r.GetTierMask(), CashOK: r.GetCashOk(), PendingOffline: r.GetPendingOffline()}, nil
}
