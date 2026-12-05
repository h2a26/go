package grpcx_test

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/devca"
	"github.com/h2a26/go/internal/grpcx"
)

// TestPolicy runs a ledger server in mtls mode with a policy and calls it as several
// services: allowed calls reach the (unimplemented) handler, the rest are refused.
func TestPolicy(t *testing.T) {
	dir := t.TempDir()
	if err := devca.Ensure(dir, false, "ledger", "driver-bff", "trip", "ops-bff", grpcx.Developer); err != nil {
		t.Fatal(err)
	}
	as := func(name string, dev bool) *grpcx.Mesh {
		m, err := grpcx.NewMesh(dir, name, dev)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	grpcx.UseMesh(as("ledger", true))
	t.Cleanup(func() { grpcx.UseMesh(nil) })
	srv := grpcx.NewServer(grpcx.ServerOptions{Service: "ledger.rh", Policy: grpcx.Policy{
		ledgerv1.LedgerService_GetEarnings_FullMethodName: {Callers: []string{"driver-bff"}},
		ledgerv1.LedgerService_GetBalances_FullMethodName: {Staff: []string{"finance"}},
	}})
	ledgerv1.RegisterLedgerServiceServer(srv.Server, ledgerv1.UnimplementedLedgerServiceServer{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	call := func(caller string, method string, md ...string) (codes.Code, string) {
		t.Helper()
		grpcx.UseMesh(as(caller, false))
		cc, err := grpcx.Dial(ln.Addr().String(), grpcx.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer cc.Close()
		ctx := metadata.AppendToOutgoingContext(context.Background(), md...)
		c := ledgerv1.NewLedgerServiceClient(cc)
		if method == "earnings" {
			_, err = c.GetEarnings(ctx, &ledgerv1.GetEarningsRequest{})
		} else {
			_, err = c.GetBalances(ctx, &ledgerv1.GetBalancesRequest{})
		}
		return status.Code(err), apperr.ReasonOf(grpcx.FromStatus(err))
	}
	for _, c := range []struct {
		name, caller, method string
		md                   []string
		want                 codes.Code
		reason               string
	}{
		{"listed caller", "driver-bff", "earnings", nil, codes.Unimplemented, ""},
		{"unlisted caller", "trip", "earnings", nil, codes.PermissionDenied, grpcx.ReasonCallerNotAllowed},
		{"unlisted method", "driver-bff", "balances", nil, codes.PermissionDenied, grpcx.ReasonCallerNotAllowed},
		{"staff metadata from a non-ops caller", "driver-bff", "earnings", []string{"x-staff-id", "s1", "x-staff-roles", "finance"}, codes.PermissionDenied, grpcx.ReasonStaffNotAllowed},
		{"ops-bff with the role", "ops-bff", "balances", []string{"x-staff-id", "s1", "x-staff-roles", "cs_l1,finance"}, codes.Unimplemented, ""},
		{"ops-bff with another role", "ops-bff", "balances", []string{"x-staff-id", "s1", "x-staff-roles", "cs_l1"}, codes.PermissionDenied, grpcx.ReasonStaffNotAllowed},
		{"ops-bff without staff", "ops-bff", "balances", nil, codes.PermissionDenied, grpcx.ReasonStaffNotAllowed},
		{"developer locally", grpcx.Developer, "balances", nil, codes.Unimplemented, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, reason := call(c.caller, c.method, c.md...); got != c.want || reason != c.reason {
				t.Fatalf("got %v %q, want %v %q", got, reason, c.want, c.reason)
			}
		})
	}

	t.Run("no certificate", func(t *testing.T) {
		cc, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer cc.Close()
		if _, err := ledgerv1.NewLedgerServiceClient(cc).GetEarnings(context.Background(), &ledgerv1.GetEarningsRequest{}); status.Code(err) != codes.Unavailable {
			t.Fatalf("plaintext call: %v", err)
		}
	})
}
