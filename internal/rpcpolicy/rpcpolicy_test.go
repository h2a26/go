package rpcpolicy

import (
	"context"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/grpcx"
)

// request builds an empty request message of a full method name.
func request(t *testing.T, method string) protoreflect.Message {
	t.Helper()
	svc, name, _ := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(svc))
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	m := d.(protoreflect.ServiceDescriptor).Methods().ByName(protoreflect.Name(name))
	if m == nil {
		t.Fatalf("%s: no such method", method)
	}
	return dynamicpb.NewMessage(m.Input())
}

func user(sub, role string) context.Context {
	c := &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: sub}, Role: role}
	return authn.WithClaims(context.Background(), c)
}

// TestEveryUserRPCRefusesASecondUser is conventions §5.1's "a test per RPC that calls it
// as a second user", for every rule at once: the owner passes, another user of the same
// role gets NOT_FOUND, a user of another role is refused, and a BFF call without the
// user's token is refused.
func TestEveryUserRPCRefusesASecondUser(t *testing.T) {
	n := 0
	for svc, rules := range subjects {
		policy := For(svc)
		for method, r := range rules {
			if _, ok := policy[method]; !ok {
				t.Errorf("%s has a user rule but no caller rule", method)
			}
			req := request(t, method)
			if r.Field != "" {
				fd := req.Descriptor().Fields().ByName(protoreflect.Name(r.Field))
				if fd == nil {
					t.Fatalf("%s has no field %s", method, r.Field)
				}
				req.Set(fd, protoreflect.ValueOfString("owner"))
			}
			msg := req.Interface()
			role := r.Role
			if role == "" {
				role = Rider
			}
			if err := authn.CheckSubject(user("owner", role), rules, method, msg); err != nil {
				t.Errorf("%s as its owner: %v", method, err)
			}
			if r.Field != "" {
				err := authn.CheckSubject(user("someone-else", role), rules, method, msg)
				if apperr.KindOf(err) != apperr.NotFound || apperr.ReasonOf(err) != r.NotFound {
					t.Errorf("%s as a second user: %v", method, err)
				}
			}
			if r.Role != "" {
				other := map[string]string{Rider: Driver, Driver: Rider}[r.Role]
				if err := authn.CheckSubject(user("owner", other), rules, method, msg); apperr.KindOf(err) != apperr.PermissionDenied {
					t.Errorf("%s as a %s: %v", method, other, err)
				}
			}
			for _, bff := range []string{RiderBFF, DriverBFF} {
				ctx := grpcx.WithCaller(context.Background(), bff)
				if err := authn.CheckSubject(ctx, rules, method, msg); apperr.KindOf(err) != apperr.Unauthenticated {
					t.Errorf("%s from %s without a token: %v", method, bff, err)
				}
			}
			n++
		}
	}
	if n < 30 {
		t.Fatalf("only %d rules checked", n)
	}
}

// TestPolicyNamesRealMethods catches a table entry for an RPC that does not exist.
func TestPolicyNamesRealMethods(t *testing.T) {
	for _, svc := range Services() {
		for method, r := range For(svc) {
			request(t, method)
			if len(r.Callers) == 0 && len(r.Staff) == 0 {
				t.Errorf("%s allows nobody", method)
			}
		}
	}
}
