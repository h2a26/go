package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"

	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
)

type fakeIdentity struct {
	identityv1.IdentityServiceClient
	name string
}

func (f *fakeIdentity) GetProfile(context.Context, *identityv1.GetProfileRequest, ...grpc.CallOption) (*identityv1.GetProfileResponse, error) {
	return &identityv1.GetProfileResponse{Name: f.name}, nil
}

func (f *fakeIdentity) UpdateProfile(_ context.Context, r *identityv1.UpdateProfileRequest, _ ...grpc.CallOption) (*identityv1.UpdateProfileResponse, error) {
	f.name = strings.TrimSpace(r.GetName())
	return &identityv1.UpdateProfileResponse{Name: f.name}, nil
}

// The rider's own name (identity TSD §5.9): absent until given, and returned as kept.
func TestMe(t *testing.T) {
	e := newEnv(t)
	if res, m := e.do(t, "GET", "/v1/me", "r1", ""); res.Code != 200 || len(m) != 0 {
		t.Fatalf("no name yet: %d %v", res.Code, m)
	}
	if res, m := e.do(t, "PUT", "/v1/me", "r1", `{"name":" Mei Ling "}`); res.Code != 200 || m["name"] != "Mei Ling" {
		t.Fatalf("%d %v", res.Code, m)
	}
	if res, m := e.do(t, "GET", "/v1/me", "r1", ""); res.Code != 200 || m["name"] != "Mei Ling" {
		t.Fatalf("%d %v", res.Code, m)
	}
	for user, want := range map[string]int{"": 401, "r1": 422} {
		if res, _ := e.do(t, "PUT", "/v1/me", user, `{}`); res.Code != want {
			t.Fatalf("%q: %d", user, res.Code)
		}
	}
}

func TestDefaultCardIsSetForTheCaller(t *testing.T) {
	e := newEnv(t)
	const card = "0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c"
	if res, _ := e.do(t, "PUT", "/v1/payment-methods/"+card+"/default", "r1", ""); res.Code != 204 {
		t.Fatalf("status %d", res.Code)
	}
	if want := "r1 " + card; e.payments.asked != want {
		t.Fatalf("asked %q, want %q", e.payments.asked, want)
	}
}
