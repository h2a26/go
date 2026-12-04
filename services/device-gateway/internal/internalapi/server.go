// Package internalapi serves rh.device.v1.GatewayInternalService (gateway TSD §3.1): push-router
// writes frames to this pod's streams, and other pods close streams that moved to them.
package internalapi

import (
	"context"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/services/device-gateway/internal/hub"
)

// Observer sees each frame before it is written (deviceapi.Server.Observe).
type Observer interface {
	Observe(user string, e *devicev1.DeviceEnvelope)
}

// Server implements devicev1.GatewayInternalServiceServer.
type Server struct {
	devicev1.UnimplementedGatewayInternalServiceServer
	Hub      *hub.Hub
	Observer Observer
}

func (s *Server) Deliver(_ context.Context, r *devicev1.DeliverRequest) (*devicev1.DeliverResponse, error) {
	out := &devicev1.DeliverResponse{Delivered: make([]bool, len(r.GetDeliveries()))}
	for i, d := range r.GetDeliveries() {
		if s.Observer != nil {
			s.Observer.Observe(d.GetUserId(), d.GetEnvelope())
		}
		out.Delivered[i] = s.Hub.Deliver(d.GetUserId(), d.GetEpoch(), d.GetEnvelope())
	}
	return out, nil
}

func (s *Server) Disconnect(_ context.Context, r *devicev1.DisconnectRequest) (*devicev1.DisconnectResponse, error) {
	s.Hub.Disconnect(r.GetUserId(), r.GetEpoch(), hub.ReasonReplaced)
	return &devicev1.DisconnectResponse{}, nil
}
