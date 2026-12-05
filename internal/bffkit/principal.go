// Package bffkit is what the three BFFs share (BFF TSD §3): the middleware chain (version gate,
// authentication, endpoint policy, rate limits, request validation against the OpenAPI spec,
// idempotency, deadlines), RFC 9457 problems, and forwarding the caller's identity to domain
// services.
package bffkit

import (
	"context"
	"github.com/h2a26/go/internal/grpcx"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// Principal is who is calling: an app user (rider or driver) with their access token, or a
// staff member signed in through the IdP.
type Principal struct {
	UserID   string // token subject, or the staff member's IdP subject
	Role     string // rider, driver or staff
	SID      string // session
	DeviceID string
	City     string
	DevOK    bool
	ACR      string
	Token    string   // the bearer token, forwarded to domain services (conventions §5.1)
	Roles    []string // staff roles from the IdP
	Name     string   // staff display name
	CSRF     string   // staff session's CSRF token
}

// HasRole reports whether a staff principal holds any of roles.
func (p *Principal) HasRole(roles ...string) bool {
	for _, r := range roles {
		for _, have := range p.Roles {
			if r == have {
				return true
			}
		}
	}
	return false
}

type principalKey struct{}

// WithPrincipal returns ctx carrying p.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the caller, or nil on public routes.
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

// StaffAction is the audit context of a staff write, forwarded as x-reason and x-case-id.
type StaffAction struct{ Reason, CaseID string }

type staffActionKey struct{}

// WithStaffAction returns ctx whose domain calls carry the action's reason and case.
func WithStaffAction(ctx context.Context, a StaffAction) context.Context {
	return context.WithValue(ctx, staffActionKey{}, a)
}

// Forward is a gRPC client interceptor that passes the caller's identity to domain services:
// the user's access token as `authorization`, or a staff member as `x-staff-id`,
// `x-staff-roles`, `x-reason` and `x-case-id` (BFF TSD §5.5, conventions §5.1).
func Forward() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if ip, _ := ctx.Value(clientIPKey{}).(string); ip != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, grpcx.ClientIPHeader, ip)
		}
		if p := PrincipalFrom(ctx); p != nil {
			switch {
			case p.Token != "":
				ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+p.Token)
			case p.Role == RoleStaff:
				kv := []string{"x-staff-id", p.UserID, "x-staff-roles", strings.Join(p.Roles, ",")}
				if a, ok := ctx.Value(staffActionKey{}).(StaffAction); ok {
					kv = append(kv, "x-reason", a.Reason)
					if a.CaseID != "" {
						kv = append(kv, "x-case-id", a.CaseID)
					}
				}
				ctx = metadata.AppendToOutgoingContext(ctx, kv...)
			}
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// Roles of principals.
const (
	RoleRider  = "rider"
	RoleDriver = "driver"
	RoleStaff  = "staff"
)

type clientIPKey struct{}

// WithClientIP returns ctx carrying the client's address (tests).
func WithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}
