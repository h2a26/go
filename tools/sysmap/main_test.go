package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/h2a26/go/tools/sysmap/scan"
)

// The map on disk is the map of this source, and every flow in flows.go is real.
func TestTheMapIsCurrent(t *testing.T) {
	files, err := generate("../..")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join("../..", name))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s is stale: run make sysmap", name)
		}
	}
}

// A flow that names something the source does not have is refused.
func TestAFlowMustBeReal(t *testing.T) {
	sys, err := scan.Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	m := newModel(sys)
	for name, s := range map[string]step{
		"endpoint": tap(riderApp, "POST /nothing"),
		"rpc":      call("identity", "TripService/GetTrip", ""),
		"producer": event("identity", "TripRequested"),
		"message":  phone("trip", "NoSuchMessage", riderApp),
		"sender":   phone("payments", "TripUpdated", riderApp),
		"job":      job("trip", "no-job", ""),
		"stream":   stream(riderApp, "DeviceService/Nothing", ""),
	} {
		if _, bad := m.compile(flow{ID: "x", Steps: []step{s}}); len(bad) != 1 || !strings.HasPrefix(bad[0], "flow x: ") {
			t.Errorf("%s: %q, want one problem", name, bad)
		}
	}
	for _, f := range flows {
		if d, bad := m.compile(f); len(bad) > 0 || len(d.Arrows) < len(f.Steps) {
			t.Errorf("%s: %q", f.ID, bad)
		}
	}
}
