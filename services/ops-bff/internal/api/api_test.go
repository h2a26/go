package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/h2a26/go/gen/openapi/opsapi"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	opsv1 "github.com/h2a26/go/gen/rh/ops/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/params"
)

// roleAuth signs the request in as staff "s1" with the roles in X-Test-Roles and applies
// the route's roles like staff.Auth.
type roleAuth struct{}

func (roleAuth) Authenticate(r *http.Request, pol bffkit.Policy) (*bffkit.Principal, error) {
	p := &bffkit.Principal{UserID: "s1", Role: bffkit.RoleStaff, Roles: strings.Split(r.Header.Get("X-Test-Roles"), ",")}
	if len(pol.Roles) > 0 && !p.HasRole(pol.Roles...) {
		return nil, bffkit.NewProblem(Domain, 403, "ROLE_REQUIRED", "")
	}
	return p, nil
}

type recorder struct {
	mu      sync.Mutex
	records []*opsv1.AuditRecorded
	fail    bool
}

func (r *recorder) Record(_ context.Context, a *opsv1.AuditRecorded) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		return errors.New("broker down")
	}
	r.records = append(r.records, a)
	return nil
}

type fakeSupply struct {
	supplyv1.DriverSupplyServiceClient
	suspended []*supplyv1.SuspendDriverRequest
	refuse    error
	// recorded is how many audit records existed when the domain call arrived.
	rec      *recorder
	recorded int
}

func (f *fakeSupply) GetDriver(context.Context, *supplyv1.GetDriverRequest, ...grpc.CallOption) (*supplyv1.GetDriverResponse, error) {
	return &supplyv1.GetDriverResponse{Driver: &supplyv1.Driver{Status: "ACTIVE"}}, nil
}

func (f *fakeSupply) SuspendDriver(_ context.Context, r *supplyv1.SuspendDriverRequest, _ ...grpc.CallOption) (*supplyv1.SuspendDriverResponse, error) {
	f.recorded = len(f.rec.records)
	if f.refuse != nil {
		return nil, f.refuse
	}
	f.suspended = append(f.suspended, r)
	return &supplyv1.SuspendDriverResponse{DriverStatus: "SUSPENDED", Action: &supplyv1.DriverAction{ActionId: "a1"}}, nil
}

type env struct {
	h      http.Handler
	rec    *recorder
	supply *fakeSupply
}

func newEnv(t *testing.T) *env {
	t.Helper()
	spec, err := opsapi.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	e := &env{rec: rec, supply: &fakeSupply{rec: rec}}
	kit := bffkit.New(bffkit.Config{Name: "ops-bff", Spec: spec, Routes: Routes(), Auth: roleAuth{}})
	e.h = Handler(kit, &API{Clients: Clients{Supply: e.supply}, Audit: rec})
	return e
}

const driver = "44444444-4444-4444-4444-444444444444"

func (e *env) suspend(t *testing.T, roles string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/drivers/"+driver+"/suspend",
		strings.NewReader(`{"reason_code":"SAFETY_REPORT","evidence_category":"RIDER_REPORT","note":"two reports","case_id":"0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", "key-0000001")
	r.Header.Set("X-CSRF-Token", "t")
	r.Header.Set("X-Test-Roles", roles)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w, m
}

func TestEveryOperationHasAPolicy(t *testing.T) {
	spec, _ := opsapi.GetSpec()
	if bad := bffkit.CheckRoutes(spec, Routes()); len(bad) > 0 {
		t.Fatal(bad)
	}
}

// The contract once had a narrower pattern than the services: the console could not reach three sets, such as
// driver-supply.service_rules, and the kit refused them before any service saw the request.
func TestEveryParameterSetCanBeNamed(t *testing.T) {
	spec, _ := opsapi.GetSpec()
	if got := spec.Components.Parameters["ParamName"].Value.Schema.Value.Pattern; got != params.NamePattern {
		t.Errorf("the contract takes %s, a set may be called %s", got, params.NamePattern)
	}
}

// What a safety lead may do beyond an agent, and what both may (FSD Ops Console §1, SAF-BR-12).
func TestTheSafetyLeadsActions(t *testing.T) {
	r := Routes()
	if got := r["POST /v1/drivers/{driverId}/deactivate"].Roles; !slices.Equal(got, []string{SafetyLead}) {
		t.Errorf("deactivating a driver for good: %v", got)
	}
	for route, p := range r {
		if slices.Contains(p.Roles, Safety) && !slices.Contains(p.Roles, SafetyLead) {
			t.Errorf("%s: an agent may, the lead may not", route)
		}
	}
}

func TestAuditBeforeAction(t *testing.T) {
	e := newEnv(t)
	res, m := e.suspend(t, Safety)
	if res.Code != 200 || m["driver_status"] != "SUSPENDED" || m["audit_id"] == "" {
		t.Fatalf("%d %v", res.Code, m)
	}
	if e.supply.recorded != 1 {
		t.Fatalf("the domain call came with %d audit records stored, want the intent first", e.supply.recorded)
	}
	if len(e.rec.records) != 2 {
		t.Fatalf("records %v", e.rec.records)
	}
	in, out := e.rec.records[0], e.rec.records[1]
	if in.GetPhase() != "INTENT" || out.GetPhase() != "RESULT" || in.GetAuditId() != out.GetAuditId() || in.GetAuditId() != m["audit_id"] {
		t.Fatalf("phases %v / %v", in, out)
	}
	if in.GetStaffId() != "s1" || in.GetAction() != "driver.suspend" || in.GetSubjectId() != driver || in.GetReasonCode() != "SAFETY_REPORT" ||
		in.GetCaseId() != "0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c" || in.GetNote() != "two reports" || in.GetRequestId() != "key-0000001" {
		t.Fatalf("intent %v", in)
	}
	if out.GetOutcome() != "OK" || out.GetBefore()["status"] != "ACTIVE" || out.GetAfter()["status"] != "SUSPENDED" {
		t.Fatalf("result %v", out)
	}
	if s := e.supply.suspended[0]; s.GetActor() != "s1" || s.GetCaseId() != "0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c" {
		t.Fatalf("suspend request %v", s)
	}
}

func TestNoAuditNoAction(t *testing.T) {
	e := newEnv(t)
	e.rec.fail = true
	res, m := e.suspend(t, Safety)
	if res.Code != 503 || m["type"] != "https://errors.ops-bff.rh/AUDIT_UNAVAILABLE" || res.Header().Get("Retry-After") == "" {
		t.Fatalf("%d %v", res.Code, m)
	}
	if len(e.supply.suspended) != 0 {
		t.Fatal("the action was sent without an audit record")
	}
}

func TestRefusedActionIsAuditedWithItsOutcome(t *testing.T) {
	e := newEnv(t)
	st, _ := status.New(codes.FailedPrecondition, "already suspended").WithDetails(&errdetails.ErrorInfo{Reason: "ILLEGAL_TRANSITION", Domain: "driver-supply.rh"})
	e.supply.refuse = grpcx.FromStatus(st.Err())
	res, m := e.suspend(t, Safety)
	if res.Code != 409 || m["type"] != "https://errors.driver-supply.rh/ILLEGAL_TRANSITION" {
		t.Fatalf("%d %v", res.Code, m)
	}
	if len(e.rec.records) != 2 || e.rec.records[1].GetOutcome() != "https://errors.driver-supply.rh/ILLEGAL_TRANSITION" {
		t.Fatalf("records %v", e.rec.records)
	}
}

func TestRolesPerRoute(t *testing.T) {
	e := newEnv(t)
	for _, roles := range []string{CSL1, CSL2, Onboarding, Admin} {
		if res, m := e.suspend(t, roles); res.Code != 403 || m["type"] != "https://errors.ops-bff.rh/ROLE_REQUIRED" {
			t.Fatalf("%s: %d %v", roles, res.Code, m)
		}
	}
	if len(e.rec.records) != 0 || len(e.supply.suspended) != 0 {
		t.Fatal("a refused role reached the audit log or the domain")
	}
}
