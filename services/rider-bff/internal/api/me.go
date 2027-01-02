package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/riderapi"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// GetMe is the rider's own name (identity TSD §5.9).
func (a *API) GetMe(ctx context.Context, _ riderapi.GetMeRequestObject) (riderapi.GetMeResponseObject, error) {
	res, err := a.Identity.GetProfile(ctx, &identityv1.GetProfileRequest{})
	if err != nil {
		return nil, err
	}
	return riderapi.GetMe200JSONResponse{Name: bffkit.Opt(res.GetName())}, nil
}

// UpdateMe changes it.
func (a *API) UpdateMe(ctx context.Context, r riderapi.UpdateMeRequestObject) (riderapi.UpdateMeResponseObject, error) {
	res, err := a.Identity.UpdateProfile(ctx, &identityv1.UpdateProfileRequest{Name: r.Body.Name})
	if err != nil {
		return nil, err
	}
	return riderapi.UpdateMe200JSONResponse{Name: bffkit.Opt(res.GetName())}, nil
}
