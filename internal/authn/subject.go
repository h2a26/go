package authn

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
)

// Subject says whose RPC this is when an end user calls it through a BFF (conventions
// §5.1, threat model TM-07/13). Field names the request field that must equal the
// token's subject ("" when the service checks the resource itself, e.g. GetTrip); Role,
// when set, is the role the token must carry; NotFound is the reason of the NOT_FOUND
// answered on a mismatch, so IDs cannot be probed.
type Subject struct {
	Field    string
	Role     string
	NotFound string
}

// Subjects maps full RPC method names to their Subject rule.
type Subjects map[string]Subject

// UserFacing are the callers that act for an end user and must forward their token on
// every RPC with a Subject rule (ADR-0017): a BFF that forgot it would otherwise be
// taken for a service call.
var UserFacing = map[string]bool{"rider-bff": true, "driver-bff": true}

// Reasons.
const (
	ReasonUserRequired = "USER_TOKEN_REQUIRED"
	ReasonWrongRole    = "WRONG_ROLE"
)

// SubjectInterceptor enforces the rules after UnaryServerInterceptor verified the token.
// Calls without a user (service-to-service, staff through ops-bff) pass unless the
// caller is user-facing.
func SubjectInterceptor(rules Subjects) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		if err := CheckSubject(ctx, rules, info.FullMethod, req); err != nil {
			return nil, err
		}
		return h(ctx, req)
	}
}

// CheckSubject applies the rule for method to one request.
func CheckSubject(ctx context.Context, rules Subjects, method string, req any) error {
	r, ok := rules[method]
	if !ok {
		return nil
	}
	c := FromContext(ctx)
	if c == nil {
		if UserFacing[grpcx.Caller(ctx)] {
			return apperr.New(apperr.Unauthenticated, ReasonUserRequired, "this call needs the user's token")
		}
		return nil
	}
	if r.Role != "" && c.Role != r.Role {
		return apperr.New(apperr.PermissionDenied, ReasonWrongRole, "not available to a "+c.Role)
	}
	if r.Field == "" {
		return nil
	}
	m, ok := req.(proto.Message)
	if !ok {
		return apperr.New(apperr.Internal, "", "request is not a protobuf message")
	}
	fd := m.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(r.Field))
	if fd == nil || fd.Kind() != protoreflect.StringKind {
		return apperr.New(apperr.Internal, "", "subject field "+r.Field+" is not a string field of "+method)
	}
	if m.ProtoReflect().Get(fd).String() != c.Subject {
		return apperr.New(apperr.NotFound, r.NotFound, "not found")
	}
	return nil
}

// Owns reports whether the call may see a resource owned by or involving users: true
// for calls without a user (service and staff calls, already limited by the RPC policy),
// otherwise only when the token's subject is one of users.
func Owns(ctx context.Context, users ...string) bool {
	c := FromContext(ctx)
	if c == nil {
		return true
	}
	for _, u := range users {
		if u != "" && u == c.Subject {
			return true
		}
	}
	return false
}

// ServerInterceptors are what a domain service with user-owned resources installs
// (grpcx.ServerOptions.Interceptors): token verification against identity's JWKS, then
// its Subject rules. <PREFIX>_TOKEN_ISSUER (default the local identity) and
// <PREFIX>_JWKS_URL configure it; deny may be nil (BFFs check revocation first).
func ServerInterceptors(e interface {
	String(key, def string) string
}, prefix string, deny DenyList, rules Subjects) []grpc.UnaryServerInterceptor {
	issuer := e.String(prefix+"_TOKEN_ISSUER", "http://localhost:9202")
	v := &Verifier{Issuer: issuer, Keys: &KeySet{URL: e.String(prefix+"_JWKS_URL", issuer+"/.well-known/jwks.json")}, Deny: deny}
	return []grpc.UnaryServerInterceptor{UnaryServerInterceptor(v, nil), SubjectInterceptor(rules)}
}
