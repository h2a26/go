package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/trace"
)

// Tunnel marks a stretch with no GNSS (SMART Tunnel, underpasses, covered car parks).
type Tunnel struct {
	geo.Point
	RadiusM float64 `json:"radius_m"`
}

// Meta is the sidecar JSON of a recorded drive.
type Meta struct {
	ID string `json:"id"`
	// TruthKm is the ground-truth distance: OBD-II odometer, or calibrated speed
	// integration (spike S-02 §2); TruthSource says which.
	TruthKm     float64  `json:"truth_km"`
	TruthSource string   `json:"truth_source"`
	Car         string   `json:"car,omitempty"`
	Tunnels     []Tunnel `json:"tunnels,omitempty"`
	// TollsPaid lists tolls in the order paid (Touch 'n Go statement): the plaza ID on open
	// systems, "ENTRY>EXIT" plaza IDs on closed systems.
	TollsPaid []string `json:"tolls_paid,omitempty"`
	Notes     string   `json:"notes,omitempty"`
}

// Drive is one recorded drive: GNSS fixes plus ground truth.
type Drive struct {
	Meta   Meta
	Points []trace.Point
}

// loadDrives reads every <id>.csv with its <id>.json from dir.
func loadDrives(dir string) ([]Drive, error) {
	metas, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(metas)
	var out []Drive
	for _, m := range metas {
		b, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		var d Drive
		if err := json.Unmarshal(b, &d.Meta); err != nil {
			return nil, fmt.Errorf("%s: %w", m, err)
		}
		if d.Meta.TruthKm <= 0 {
			return nil, fmt.Errorf("%s: truth_km must be positive", m)
		}
		if d.Meta.ID == "" {
			d.Meta.ID = strings.TrimSuffix(filepath.Base(m), ".json")
		}
		f, err := os.Open(strings.TrimSuffix(m, ".json") + ".csv")
		if err != nil {
			return nil, err
		}
		d.Points, err = readPoints(f)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Meta.ID, err)
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no drives (*.json + *.csv) in %s", dir)
	}
	return out, nil
}

// readPoints parses t_ms,lat,lng,acc with a header row.
func readPoints(r io.Reader) ([]trace.Point, error) {
	recs, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	var out []trace.Point
	for i, rec := range recs {
		if i == 0 && rec[0] == "t_ms" {
			continue
		}
		if len(rec) < 4 {
			return nil, fmt.Errorf("line %d: want t_ms,lat,lng,acc", i+1)
		}
		var v [4]float64
		for j := range v {
			if v[j], err = strconv.ParseFloat(rec[j], 64); err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
		}
		out = append(out, trace.Point{Point: geo.Point{Lat: v[1], Lng: v[2]}, T: time.UnixMilli(int64(v[0])), AccuracyM: v[3]})
	}
	return out, nil
}

func writeDrive(dir string, d Drive) error {
	b, _ := json.MarshalIndent(d.Meta, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, d.Meta.ID+".json"), b, 0o644); err != nil {
		return err
	}
	var sb strings.Builder
	sb.WriteString("t_ms,lat,lng,acc\n")
	for _, p := range d.Points {
		fmt.Fprintf(&sb, "%d,%.7f,%.7f,%.1f\n", p.T.UnixMilli(), p.Lat, p.Lng, p.AccuracyM)
	}
	return os.WriteFile(filepath.Join(dir, d.Meta.ID+".csv"), []byte(sb.String()), 0o644)
}

// resample keeps the first fix in each interval, as the app's 2 s on-trip pings would.
func resample(pts []trace.Point, every time.Duration) []trace.Point {
	if every <= 0 || len(pts) == 0 {
		return pts
	}
	out := []trace.Point{pts[0]}
	for _, p := range pts[1:] {
		if p.T.Sub(out[len(out)-1].T) >= every {
			out = append(out, p)
		}
	}
	return out
}
