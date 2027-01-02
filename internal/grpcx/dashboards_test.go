package grpcx

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// The library names the metrics and labels of a call, and an update may rename them: the dashboards then show no
// error at all, and say nothing about it. So one failing call is recorded, and every rpc_ name that the dashboards
// ask for has to be among what was recorded.
func TestDashboardsUseTheNamesThatAreSent(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	before := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	defer otel.SetMeterProvider(before)

	srv := newBare(t, &fakeHealth{mode: "plain"})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	cc, err := Dial(ln.Addr().String(), ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	if _, err = healthpb.NewHealthClient(cc).Check(context.Background(), &healthpb.HealthCheckRequest{}); err == nil {
		t.Fatal("the call should fail")
	}
	srv.GracefulStop() // the server records a call only after its answer has left

	var rm metricdata.ResourceMetrics
	if err = reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	sent := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			h, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				continue
			}
			// As Prometheus stores it: the unit, then one series each for the count, the sum and the buckets.
			name := strings.ReplaceAll(m.Name, ".", "_") + "_seconds"
			sent[name+"_count"], sent[name+"_sum"], sent[name+"_bucket"] = true, true, true
			for _, p := range h.DataPoints {
				for _, kv := range p.Attributes.ToSlice() {
					sent[strings.ReplaceAll(string(kv.Key), ".", "_")] = true
				}
			}
		}
	}

	files, err := filepath.Glob("../../deploy/local/observability/grafana/dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboards: %v", err)
	}
	names := regexp.MustCompile(`\brpc_[a-z_]+\b`)
	used := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		missing := map[string]bool{}
		for _, n := range names.FindAllString(string(raw), -1) {
			used++
			if !sent[n] && !missing[n] {
				missing[n] = true
				t.Errorf("%s asks for %s, which no call sends", filepath.Base(f), n)
			}
		}
	}
	if used == 0 {
		t.Error("the dashboards ask for no rpc_ name: is the pattern still right?")
	}
}
