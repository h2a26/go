// Package grpcapi serves rh.identity.v1.IdentityService and the JWKS document. Errors are
// apperr values; grpcx turns them into status codes with ErrorInfo reasons.
package grpcapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"google.golang.org/grpc/metadata"

	"github.com/google/uuid"

	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/identity/internal/app"
)

// Server implements identityv1.IdentityServiceServer.
type Server struct {
	identityv1.UnimplementedIdentityServiceServer
	App *app.Service
}

func required(kv ...string) error {
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == "" {
			return apperr.New(apperr.Invalid, "", kv[i]+" is required")
		}
	}
	return nil
}

func isUUID(name, v string) error {
	if _, err := uuid.Parse(v); err != nil {
		return apperr.New(apperr.Invalid, "", name+" must be a UUID")
	}
	return nil
}

func (s *Server) StartOtp(ctx context.Context, r *identityv1.StartOtpRequest) (*identityv1.StartOtpResponse, error) {
	if err := required("phone", r.GetPhone(), "device_id", r.GetDeviceId()); err != nil {
		return nil, err
	}
	c, err := s.App.StartOtp(ctx, app.StartOtp{Phone: r.GetPhone(), Role: r.GetRole(), DeviceID: r.GetDeviceId(),
		Attestation: r.GetAttestation(), ChannelPref: r.GetChannelPref(), Lang: r.GetLang(), ClientIP: clientIP(ctx)})
	if err != nil {
		return nil, err
	}
	return &identityv1.StartOtpResponse{ChallengeId: c.ID, Channel: c.Channel, ExpiresAtMs: c.ExpiresAt.UnixMilli(),
		ResendAfterMs: c.ResendAfter.UnixMilli()}, nil
}

func (s *Server) VerifyOtp(ctx context.Context, r *identityv1.VerifyOtpRequest) (*identityv1.VerifyOtpResponse, error) {
	if err := required("challenge_id", r.GetChallengeId(), "code", r.GetCode(), "device_id", r.GetDeviceId(),
		"device.platform", r.GetDevice().GetPlatform()); err != nil {
		return nil, err
	}
	d := r.GetDevice()
	sess, err := s.App.VerifyOtp(ctx, app.VerifyOtp{ChallengeID: r.GetChallengeId(), Code: r.GetCode(), DeviceID: r.GetDeviceId(),
		Device: app.Device{Platform: d.GetPlatform(), Model: d.GetModel(), AppVersion: d.GetAppVersion()}})
	if err != nil {
		return nil, err
	}
	return &identityv1.VerifyOtpResponse{Session: session(sess)}, nil
}

func (s *Server) Refresh(ctx context.Context, r *identityv1.RefreshRequest) (*identityv1.RefreshResponse, error) {
	if err := required("refresh_token", r.GetRefreshToken(), "device_id", r.GetDeviceId()); err != nil {
		return nil, err
	}
	sess, err := s.App.Refresh(ctx, app.Refresh{Token: r.GetRefreshToken(), DeviceID: r.GetDeviceId(),
		RequestID: r.GetRequestId(), Attestation: r.GetAttestation()})
	if err != nil {
		return nil, err
	}
	return &identityv1.RefreshResponse{Session: session(sess)}, nil
}

func (s *Server) Logout(ctx context.Context, r *identityv1.LogoutRequest) (*identityv1.LogoutResponse, error) {
	if err := isUUID("session_id", r.GetSessionId()); err != nil {
		return nil, err
	}
	return &identityv1.LogoutResponse{}, s.App.Logout(ctx, r.GetSessionId())
}

func (s *Server) ConfirmDevice(ctx context.Context, r *identityv1.ConfirmDeviceRequest) (*identityv1.ConfirmDeviceResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if err := required("device_id", r.GetDeviceId()); err != nil {
		return nil, err
	}
	return &identityv1.ConfirmDeviceResponse{}, s.App.ConfirmDevice(ctx, r.GetDriverId(), r.GetDeviceId())
}

func (s *Server) RevokeSessions(ctx context.Context, r *identityv1.RevokeSessionsRequest) (*identityv1.RevokeSessionsResponse, error) {
	if err := isUUID("user_id", r.GetUserId()); err != nil {
		return nil, err
	}
	if err := required("reason", r.GetReason()); err != nil {
		return nil, err
	}
	n, err := s.App.RevokeSessions(ctx, r.GetUserId(), r.GetReason(), r.GetLock())
	if err != nil {
		return nil, err
	}
	return &identityv1.RevokeSessionsResponse{Revoked: int32(n)}, nil
}

func session(s app.Session) *identityv1.Session {
	return &identityv1.Session{UserId: s.UserID, SessionId: s.SessionID, AccessToken: s.Access,
		AccessExpiresAtMs: s.AccessExpires.UnixMilli(), RefreshToken: s.Refresh, RefreshExpiresAtMs: s.RefreshExpires.UnixMilli(),
		NewUser: s.NewUser, DeviceConfirmed: s.DeviceConfirmed}
}

// JWKS serves /.well-known/jwks.json. Verifiers cache it for 10 minutes (internal/authn).
func JWKS(keys func(context.Context) (authn.JWKS, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc, err := keys(r.Context())
		if err != nil {
			slog.ErrorContext(r.Context(), "jwks unavailable", obs.Err(err))
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/jwk-set+json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_ = json.NewEncoder(w).Encode(doc)
	})
}

// clientIP is the app's address the BFF forwarded, trusted only from a BFF (or, in mesh
// mode, from whoever the mesh admitted to StartOtp: the BFFs).
func clientIP(ctx context.Context) string {
	if c := grpcx.Caller(ctx); c != "" && !authn.UserFacing[c] {
		return ""
	}
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get(grpcx.ClientIPHeader); len(v) > 0 {
		return v[0]
	}
	return ""
}

func (s *Server) StartStepUp(ctx context.Context, r *identityv1.StartStepUpRequest) (*identityv1.StartStepUpResponse, error) {
	c, err := s.App.StartStepUp(ctx, r.GetPurpose(), r.GetLang())
	if err != nil {
		return nil, err
	}
	return &identityv1.StartStepUpResponse{ChallengeId: c.ID, Channel: c.Channel, ExpiresAtMs: c.ExpiresAt.UnixMilli(),
		ResendAfterMs: c.ResendAfter.UnixMilli()}, nil
}

func (s *Server) CompleteStepUp(ctx context.Context, r *identityv1.CompleteStepUpRequest) (*identityv1.CompleteStepUpResponse, error) {
	if err := required("challenge_id", r.GetChallengeId(), "code", r.GetCode()); err != nil {
		return nil, err
	}
	t, err := s.App.CompleteStepUp(ctx, r.GetChallengeId(), r.GetCode())
	if err != nil {
		return nil, err
	}
	return &identityv1.CompleteStepUpResponse{AccessToken: t.Access, ExpiresAtMs: t.ExpiresAt.UnixMilli(), Purpose: t.Purpose}, nil
}

func (s *Server) GetProfile(ctx context.Context, _ *identityv1.GetProfileRequest) (*identityv1.GetProfileResponse, error) {
	name, err := s.App.Name(ctx)
	if err != nil {
		return nil, err
	}
	return &identityv1.GetProfileResponse{Name: name}, nil
}

func (s *Server) UpdateProfile(ctx context.Context, r *identityv1.UpdateProfileRequest) (*identityv1.UpdateProfileResponse, error) {
	name, err := s.App.SetName(ctx, r.GetName())
	if err != nil {
		return nil, err
	}
	return &identityv1.UpdateProfileResponse{Name: name}, nil
}

func (s *Server) GetRiderName(ctx context.Context, r *identityv1.GetRiderNameRequest) (*identityv1.GetRiderNameResponse, error) {
	if err := isUUID("rider_id", r.GetRiderId()); err != nil {
		return nil, err
	}
	name, err := s.App.RiderName(ctx, r.GetRiderId())
	if err != nil {
		return nil, err
	}
	return &identityv1.GetRiderNameResponse{Name: name}, nil
}
