package demand

import (
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
)

var kl = geo.Point{Lat: 3.1390, Lng: 101.6869}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLayersFollowTheirCurves(t *testing.T) {
	dir := t.TempDir()
	home := geo.Offset(kl, 0, 10000)
	office := geo.Offset(kl, 180, 10000)
	write(t, dir, "homes.csv", "name,lat,lng,weight\nh,"+f(home.Lat)+","+f(home.Lng)+",1\n")
	write(t, dir, "offices.csv", "name,lat,lng,weight\no,"+f(office.Lat)+","+f(office.Lng)+",1\n")
	write(t, dir, "demand.json", `{"background":0,"layers":[
	  {"name":"homes","file":"homes.csv","weight":1,"radius_m":200,"origin_curve":"home_origin","destination_curve":"home_destination"},
	  {"name":"offices","file":"offices.csv","weight":1,"radius_m":200,"origin_curve":"place_origin","destination_curve":"place_destination"}]}`)
	r := rand.New(rand.NewPCG(1, 2))
	m, err := Load(filepath.Join(dir, "demand.json"), kl, r)
	if err != nil {
		t.Fatal(err)
	}
	near := func(p, q geo.Point) bool { return geo.Distance(p, q) < 300 }
	count := func(hour int, dest bool, at geo.Point) float64 {
		n := 0
		for range 4000 {
			if near(m.draw(hour, dest, r), at) {
				n++
			}
		}
		return float64(n) / 4000
	}
	// 08:00: most trips start at home and end at offices; 18:00 the reverse.
	if s := count(8, false, home); s < 0.75 {
		t.Fatalf("08:00 home origins %.2f", s)
	}
	if s := count(8, true, office); s < 0.75 {
		t.Fatalf("08:00 office destinations %.2f", s)
	}
	if s := count(18, false, office); s < 0.6 {
		t.Fatalf("18:00 office origins %.2f", s)
	}
	sh := m.Shares(8)
	if math.Abs(sh["homes"]+sh["offices"]+sh["background"]-1) > 1e-9 {
		t.Fatal(sh)
	}
}

func TestBadConfig(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "p.csv", "name,lat,lng,weight\na,3.1,101.6,1\nb,3.2,101.7,1\n")
	for _, body := range []string{
		`{"layers":[{"name":"x","file":"p.csv","weight":1,"origin_curve":"nope"}]}`,
		`{"layers":[{"name":"x","file":"p.csv","weight":0}]}`,
		`{"layers":[{"name":"x","file":"missing.csv","weight":1}]}`,
		`{"layers":[]}`,
	} {
		write(t, dir, "d.json", body)
		if _, err := Load(filepath.Join(dir, "d.json"), kl, rand.New(rand.NewPCG(1, 1))); err == nil {
			t.Errorf("%s should fail", body)
		}
	}
}

func f(x float64) string { return fmtFloat(x) }

func fmtFloat(x float64) string { return strconv.FormatFloat(x, 'f', 6, 64) }

func TestConvertOSMPlaces(t *testing.T) {
	in := `{"type":"FeatureCollection","features":[
	 {"type":"Feature","properties":{"name":"KL Sentral","railway":"station"},"geometry":{"type":"Point","coordinates":[101.6862,3.1340]}},
	 {"type":"Feature","properties":{"name":"Mall, The \"Big\" One","shop":"mall"},"geometry":{"type":"Polygon","coordinates":[[[101.0,3.0],[101.2,3.0],[101.2,3.2],[101.0,3.2]]]}},
	 {"type":"Feature","properties":{"highway":"bus_stop"},"geometry":{"type":"Point","coordinates":[101.5,3.1]}}]}`
	var out strings.Builder
	counts, err := ConvertOSMPlaces(strings.NewReader(in), &out)
	if err != nil {
		t.Fatal(err)
	}
	if counts["station"] != 1 || counts["mall"] != 1 || len(counts) != 2 {
		t.Fatal(counts)
	}
	dir := t.TempDir()
	write(t, dir, "p.csv", out.String())
	pts, err := poi.Read(filepath.Join(dir, "p.csv"))
	if err != nil || len(pts) != 2 || pts[1].Weight != 10 || math.Abs(pts[1].P.Lat-3.1) > 1e-9 {
		t.Fatal(pts, err)
	}
}
