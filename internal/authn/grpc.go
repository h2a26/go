package authn

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/h2a26/go/internal/apperr"
)

type ctxKey struct{}

// FromContext returns the verified caller, or nil for a call without a user token
// (service-to-service calls are authorised by the mesh identity alone, conventions §5.1).
func FromContext(ctx context.Context) *Claims {
	c, _ := ctx.Value(ctxKey{}).(*Claims)
	return c
}

// WithClaims returns ctx carrying c (tests and BFF middleware).
func WithClaims(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

// UnaryServerInterceptor verifies the `authorization: Bearer <jwt>` metadata the BFFs
// forward. A call without it passes through without claims; a call with a bad token
// fails UNAUTHENTICATED. sensitive says which methods never accept incident grace.
func UnaryServerInterceptor(v *Verifier, sensitive func(fullMethod string) bool) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		vals := md.Get("authorization")
		if len(vals) == 0 {
			return h(ctx, req)
		}
		tok, ok := strings.CutPrefix(vals[0], "Bearer ")
		if !ok {
			return nil, apperr.New(apperr.Unauthenticated, ReasonTokenInvalid, "authorization must be a Bearer token")
		}
		c, err := v.Verify(ctx, tok, sensitive != nil && sensitive(info.FullMethod))
		if err != nil {
			return nil, err
		}
		return h(WithClaims(ctx, c), req)
	}
}
