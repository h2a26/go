// Command matchbench measures map-matched billing distance against ground truth and
// calibrates the match-confidence threshold PRC-P-17 (spike S-02 §3.3).
//
//	matchbench synth     -pois ../routebench/testdata/kl_pois.csv -target http://valhalla:8002 -n 20 -out drives/
//	matchbench run       -drives drives/ -target http://matching:8002 -tolls toll_plazas.csv -out results.csv
//	matchbench calibrate -in results.csv
//
// A drive is <id>.csv (t_ms,lat,lng,acc at ~1 Hz) plus <id>.json (truth_km, truth_source,
// tunnels, tolls_paid). With -tolls, matched edges are mapped to toll plazas and compared
// with the tolls paid (criterion 6). `run` resamples to the app's 2 s on-trip interval, applies each degradation,
// runs MatchTrace (maps TSD §5.4) and writes one row per drive and variant.
package main

import (
	"context"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"math/rand/v2"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
	"github.com/h2a26/go/tools/internal/trace"
	"github.com/h2a26/go/tools/internal/valhalla"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	var err error
	switch os.Args[1] {
	case "synth":
		err = cmdSynth(ctx, os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "calibrate":
		err = cmdCalibrate(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Fatal("matchbench: ", err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: matchbench synth|run|calibrate [flags]")
	os.Exit(2)
}

// allVariants are the degradations of S-02 §3.3.
var allVariants = []string{"original", "drop10", "drop30", "drop50", "drop70", "noise10", "noise30", "noise50", "noise80", "tunnels", "gap2km", "spoof"}

func seedFor(parts ...string) uint64 {
	h := fnv.New64a()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return h.Sum64()
}

// degrade returns the trace for a variant, or nil when it does not apply to this drive.
func degrade(d Drive, pts []trace.Point, variant string, seed uint64) []trace.Point {
	r := rand.New(rand.NewPCG(seed, seedFor(d.Meta.ID, variant)))
	var pct float64
	switch {
	case variant == "original":
		return pts
	case variant == "tunnels":
		if len(d.Meta.Tunnels) == 0 {
			return nil
		}
		out := pts
		for _, t := range d.Meta.Tunnels {
			out = trace.RemoveWithin(out, []geo.Point{t.Point}, t.RadiusM)
		}
		return out
	case variant == "gap2km":
		return trace.Gap(pts, 2000)
	case variant == "spoof":
		return trace.SpoofJump(pts, 5000, 10)
	case strings.HasPrefix(variant, "drop"):
		if _, err := fmt.Sscanf(variant, "drop%f", &pct); err == nil {
			return trace.Drop(pts, pct/100, r)
		}
	case strings.HasPrefix(variant, "noise"):
		if _, err := fmt.Sscanf(variant, "noise%f", &pct); err == nil {
			return trace.Noise(pts, pct, r)
		}
	}
	return nil
}

type job struct {
	d       Drive
	variant string
	pts     []trace.Point
}

func runAll(ctx context.Context, c *valhalla.Client, drives []Drive, variants []string, every time.Duration, p Params, tolls *Tolls, workers int, seed uint64) []Row {
	var jobs []job
	for _, d := range drives {
		base := resample(d.Points, every)
		for _, v := range variants {
			if pts := degrade(d, base, v, seed); pts != nil {
				jobs = append(jobs, job{d, v, pts})
			}
		}
	}
	rows := make([]Row, len(jobs))
	var wg sync.WaitGroup
	ch := make(chan int)
	for range max(1, workers) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				j := jobs[i]
				o := match(ctx, c, j.pts, p, tolls)
				r := Row{Drive: j.d.Meta.ID, Variant: j.variant, Status: o.Status, TruthKm: j.d.Meta.TruthKm,
					MatchedKm: o.MatchedKm, RawKm: o.RawKm, Confidence: o.Confidence,
					Closeness: o.Closeness, NearShare: o.NearShare, GapPen: o.GapPenalty,
					TollsPaid: j.d.Meta.TollsPaid, TollsDetected: o.Tolls}
				if o.Status == "ok" {
					r.ErrPct = 100 * (o.MatchedKm - j.d.Meta.TruthKm) / j.d.Meta.TruthKm
				}
				rows[i] = r
			}
		}()
	}
	for i := range jobs {
		ch <- i
	}
	close(ch)
	wg.Wait()
	return rows
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("drives", "", "directory of drives (required)")
	target := fs.String("target", "http://localhost:8002", "Valhalla matching pool")
	out := fs.String("out", "-", "results CSV, - for stdout")
	vs := fs.String("variants", strings.Join(allVariants, ","), "comma-separated degradations")
	every := fs.Duration("resample", 2*time.Second, "ping interval to resample recorded drives to (0 = keep)")
	workers := fs.Int("workers", 8, "concurrent matches")
	seed := fs.Uint64("seed", 1, "seed for random degradations")
	p := DefaultParams()
	fs.StringVar(&p.Costing, "costing", p.Costing, "auto or motorcycle")
	fs.Float64Var(&p.NearM, "near", p.NearM, "metres from the matched path that count as near")
	fs.Float64Var(&p.GapFreeM, "gap-free", p.GapFreeM, "gaps up to this many metres carry no penalty")
	fs.Float64Var(&p.SearchRadiusM, "search-radius", p.SearchRadiusM, "Valhalla search radius, metres")
	fs.DurationVar(&p.Window, "window", p.Window, "chunk length")
	tollFile := fs.String("tolls", "", "toll plazas CSV (id,network,osm_way_ids[,OPEN|CLOSED]); enables toll scoring")
	_ = fs.Parse(args)
	var tolls *Tolls
	if *tollFile != "" {
		var err error
		if tolls, err = loadTolls(*tollFile); err != nil {
			return err
		}
	}
	if *dir == "" {
		return fmt.Errorf("run: -drives is required")
	}
	drives, err := loadDrives(*dir)
	if err != nil {
		return err
	}
	rows := runAll(ctx, valhalla.NewClient(*target, *workers), drives, strings.Split(*vs, ","), *every, p, tolls, *workers, *seed)
	w := os.Stdout
	if *out != "-" {
		f, err := os.Create(*out)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	return writeRows(w, rows)
}

func cmdCalibrate(args []string) error {
	fs := flag.NewFlagSet("calibrate", flag.ExitOnError)
	in := fs.String("in", "", "results CSV from run (required)")
	tol := fs.Float64("tol", 3, "allowed |error| in percent")
	share := fs.Float64("share", 0.95, "required share within tolerance above the threshold")
	minN := fs.Int("min-n", 30, "minimum traces above a threshold for it to count")
	_ = fs.Parse(args)
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	rows, err := readRows(f)
	if err != nil {
		return err
	}
	printCalibration(os.Stdout, calibrate(rows, *tol, *share, *minN), *tol, *share)
	return nil
}

// cmdSynth makes drives with known truth from real routes, for dry runs before the
// test drives exist. Truth is the route length, so it tests the pipeline, not the map.
func cmdSynth(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("synth", flag.ExitOnError)
	pois := fs.String("pois", "", "CSV of name,lat,lng,weight (required)")
	target := fs.String("target", "http://localhost:8002", "Valhalla routing pool")
	n := fs.Int("n", 20, "number of drives")
	out := fs.String("out", "drives", "output directory")
	noise := fs.Float64("noise", 5, "GNSS noise sigma, metres")
	seed := fs.Uint64("seed", 1, "random seed")
	_ = fs.Parse(args)
	if *pois == "" {
		return fmt.Errorf("synth: -pois is required")
	}
	ps, err := poi.Read(*pois)
	if err != nil {
		return err
	}
	if len(ps) < 2 {
		return fmt.Errorf("synth: need at least 2 POIs")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	drives, err := synthDrives(ctx, valhalla.NewClient(*target, 4), ps, *n, *noise, *seed)
	if err != nil {
		return err
	}
	for _, d := range drives {
		if err := writeDrive(*out, d); err != nil {
			return err
		}
	}
	log.Printf("wrote %d drives to %s", len(drives), *out)
	return nil
}

func synthDrives(ctx context.Context, c *valhalla.Client, ps []poi.POI, n int, noise float64, seed uint64) ([]Drive, error) {
	r := rand.New(rand.NewPCG(seed, 99))
	pk := poi.NewPicker(ps, r)
	var out []Drive
	for attempt := 0; len(out) < n && attempt < n*5; attempt++ {
		a, b := pk.Pick(), pk.Pick()
		if a.Name == b.Name {
			continue
		}
		rt, err := c.Route(ctx, []geo.Point{poi.InDisc(a.P, 300, r), poi.InDisc(b.P, 300, r)}, "auto", time.Time{})
		if err != nil || len(rt.Shape) < 2 {
			continue
		}
		length := geo.PathLength(rt.Shape)
		total := time.Duration(rt.TimeS * float64(time.Second))
		pts := trace.Synthesize(rt.Shape, time.Unix(1_800_000_000, 0), total, time.Second, noise, r)
		id := fmt.Sprintf("synth-%03d", len(out)+1)
		mid := trace.At(rt.Shape, length/2)
		out = append(out, Drive{
			Meta: Meta{ID: id, TruthKm: length / 1000, TruthSource: "synthetic_route", Notes: a.Name + " → " + b.Name,
				Tunnels: []Tunnel{{Point: mid, RadiusM: 300}}},
			Points: pts,
		})
	}
	if len(out) < n {
		return out, fmt.Errorf("only %d of %d drives could be routed", len(out), n)
	}
	return out, nil
}
