// Command fleetsim is the KL fleet simulator (test strategy §4): drivers moving on a road
// graph, riders from a demand model, and either an in-process reference dispatcher or
// the platform prototypes over gRPC (-platform grpc). It serves
// spike S-03 (pings into Kafka at real speed, with skewed load) and spike S-04 (dispatch
// quality, parameter sweeps and the v2 batched-matching comparison).
//
//	fleetsim run    -scenario tools/fleetsim/scenarios/weekday-evening-peak.json -graph kl-roads.geojson
//	fleetsim run    -scenario ... -sink kafka -brokers b-1.msk:9098 -iam -realtime   (S-03 load)
//	fleetsim run    -scenario .../concert-bukit-jalil.json -graph ... -record concert.ndjson
//	fleetsim sweep  -scenario ... -graph ... -candidates 12,20,30 -seeds 3              (S-04 E4)
//	fleetsim v2eval -in concert.ndjson -window 3s -burst-only                          (S-04 E5)
//	fleetsim pois   -in places.geojson -out places.csv                                 (OSM places → layer)
//	fleetsim run    -scenario ... -platform grpc -platform-url http://dispatch:8080 \
//	                -brokers b-1.msk:9098 -iam -events kafka                           (S-04 against the prototypes)
//	fleetsim run    -scenario ... -platform fake -speed 10                             (external-mode dry run)
//
// Without -graph a synthetic 30 km grid city is used: fine for dry runs, wrong for any
// number that goes into a report. tools/scripts/build-kv-data.sh builds the real road
// graph and place layer from the Geofabrik extract.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/h2a26/go/tools/fleetsim/demand"
	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/fleetsim/platform"
	"github.com/h2a26/go/tools/fleetsim/roadgraph"
	"github.com/h2a26/go/tools/fleetsim/v2eval"
	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
)

var klCentre = geo.Point{Lat: 3.1390, Lng: 101.6869}

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "sweep":
		err = cmdSweep(ctx, os.Args[2:])
	case "v2eval":
		err = cmdV2(os.Args[2:])
	case "pois":
		err = cmdPOIs(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Fatal("fleetsim: ", err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: fleetsim run|sweep|v2eval|pois [flags]")
	os.Exit(2)
}

// world holds the flags shared by run and sweep.
type world struct {
	scenario, graph, pois, demand string
	day                           string
	p                             engine.Params
}

func (w *world) flags(fs *flag.FlagSet) {
	fs.StringVar(&w.scenario, "scenario", "", "scenario JSON (required)")
	fs.StringVar(&w.graph, "graph", "", "road GeoJSON from osmium export (default: synthetic grid city)")
	fs.StringVar(&w.pois, "pois", "tools/routebench/testdata/kl_pois.csv", "demand POIs (name,lat,lng,weight), used when -demand is not set")
	fs.StringVar(&w.demand, "demand", "", "demand layer config (see tools/fleetsim/demand/README.md)")
	fs.StringVar(&w.day, "day", "2027-03-03", "simulated date (MYT)")
	w.p = engine.DefaultParams()
	fs.IntVar(&w.p.Candidates, "candidates", w.p.Candidates, "DSP-P-01: candidates ranked per request")
	fs.Float64Var(&w.p.SearchRadiusM, "radius", w.p.SearchRadiusM, "first search radius, metres")
	fs.Float64Var(&w.p.IdleBonusPerMin, "idle-bonus", w.p.IdleBonusPerMin, "seconds of ETA forgiven per idle minute")
	fs.Float64Var(&w.p.IdleBonusCapS, "idle-cap", w.p.IdleBonusCapS, "cap on the idle bonus, seconds")
	fs.Float64Var(&w.p.MissRate, "miss-rate", w.p.MissRate, "share of offers drivers never see (S-01 wake-up results)")
	fs.Float64Var(&w.p.AcceptBase, "accept", w.p.AcceptBase, "acceptance at a short pickup")
	fs.DurationVar(&w.p.PatienceMedian, "patience", w.p.PatienceMedian, "median rider patience while searching")
}

func (w *world) load(seed uint64) (*engine.Scenario, *roadgraph.Graph, *demand.Model, time.Time, error) {
	if w.scenario == "" {
		return nil, nil, nil, time.Time{}, fmt.Errorf("-scenario is required")
	}
	sc, err := engine.LoadScenario(w.scenario)
	if err != nil {
		return nil, nil, nil, time.Time{}, err
	}
	day, err := time.Parse("2006-01-02", w.day)
	if err != nil {
		return nil, nil, nil, time.Time{}, err
	}
	var g *roadgraph.Graph
	if w.graph == "" {
		log.Print("no -graph: using a synthetic 30 km grid city (dry runs only)")
		g = roadgraph.Grid(klCentre, 121, 250)
		// A hub outside the grid (KLIA is ~45 km away) gets its own small grid and an
		// expressway to the city, so airport scenarios can dry-run without a real graph.
		for _, ev := range sc.Events {
			if ev.Kind == "airport_queue" && geo.Distance(klCentre, ev.Centre) > 14000 {
				g.AddSatellite(geo.Lerp(ev.Centre, ev.HoldCentre, 0.5), 41, 250, 90/3.6)
			}
		}
	} else {
		f, err := os.Open(w.graph)
		if err != nil {
			return nil, nil, nil, time.Time{}, err
		}
		g, err = roadgraph.LoadGeoJSON(f)
		f.Close()
		if err != nil {
			return nil, nil, nil, time.Time{}, err
		}
		log.Printf("road graph: %d nodes", len(g.Nodes))
	}
	r := rand.New(rand.NewPCG(seed, 0xd3))
	var dm *demand.Model
	if w.demand != "" {
		dm, err = demand.Load(w.demand, klCentre, r)
	} else {
		var pois []poi.POI
		if pois, err = poi.Read(w.pois); err == nil {
			dm = demand.FromPOIs(pois, klCentre, 15000, r)
		}
	}
	if err != nil {
		return nil, nil, nil, time.Time{}, err
	}
	return sc, g, dm, day, nil
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var w world
	w.flags(fs)
	seed := fs.Uint64("seed", 1, "random seed")
	realtime := fs.Bool("realtime", false, "pace simulated seconds to the wall clock (required when feeding real services)")
	sink := fs.String("sink", "none", "where pings go: none, file:<path>, kafka")
	brokers := fs.String("brokers", "localhost:9092", "Kafka brokers, comma-separated")
	topic := fs.String("topic", "location.driver.ping.v1", "Kafka topic")
	useTLS := fs.Bool("tls", false, "TLS to Kafka (MSK port 9094)")
	useIAM := fs.Bool("iam", false, "MSK IAM authentication with the default AWS credentials (port 9098; implies -tls)")
	record := fs.String("record", "", "write a recording for v2eval here")
	out := fs.String("out", "", "write the JSON result here")
	var x extFlags
	x.register(fs)
	_ = fs.Parse(args)
	sc, g, dm, day, err := w.load(*seed)
	if err != nil {
		return err
	}
	e, err := engine.New(g, sc, w.p, dm, day, *seed)
	if err != nil {
		return err
	}
	switch {
	case *sink == "none":
	case strings.HasPrefix(*sink, "file:"):
		f, err := os.Create(strings.TrimPrefix(*sink, "file:"))
		if err != nil {
			return err
		}
		e.Sink = engine.NewNDJSONSink(f)
	case *sink == "kafka":
		if !*realtime {
			log.Print("warning: -sink kafka without -realtime sends pings as fast as the CPU allows")
		}
		if e.Sink, err = engine.NewKafkaSink(kafkaOpts(*brokers, *topic, *useTLS, *useIAM)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown -sink %q", *sink)
	}
	pctx, stop := context.WithCancel(ctx)
	defer stop()
	plat, err := x.setup(pctx, e, kafkaOpts(*brokers, *topic, *useTLS, *useIAM))
	if err != nil {
		return err
	}
	if *record != "" {
		f, err := os.Create(*record)
		if err != nil {
			return err
		}
		defer f.Close()
		e.Rec = engine.NewRecorder(f, 5*time.Second)
	}
	t0 := time.Now()
	runErr := e.Run(ctx, *realtime)
	if err := e.Sink.Close(); err != nil && runErr == nil {
		runErr = err
	}
	if e.Rec != nil {
		if err := e.Rec.Flush(); err != nil && runErr == nil {
			runErr = err
		}
	}
	if runErr != nil {
		return runErr
	}
	log.Printf("simulated %.0f min in %v", sc.Minutes, time.Since(t0).Round(time.Millisecond))
	var res any = e.M.Result
	if plat != nil {
		res = struct {
			engine.Result
			Platform platform.Report `json:"platform"`
		}{e.M.Result, plat.Report()}
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
	if *out != "" {
		return os.WriteFile(*out, b, 0o644)
	}
	return nil
}

func cmdSweep(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sweep", flag.ExitOnError)
	var w world
	w.flags(fs)
	cands := fs.String("candidates-list", "12,20,30", "DSP-P-01 values to try")
	bonuses := fs.String("idle-bonus-list", "0,10", "idle-bonus values to try")
	seeds := fs.Int("seeds", 3, "runs per combination")
	_ = fs.Parse(args)
	cl, err := floats(*cands)
	if err != nil {
		return err
	}
	bl, err := floats(*bonuses)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "candidates\tidle bonus\tseed\tfulfilment\toffers/match\tpickup p50 s\tpickup p90 s\tdouble assign\t")
	for _, c := range cl {
		for _, b := range bl {
			for s := 1; s <= *seeds; s++ {
				// Each seed gets its own demand draw, so runs differ in demand as well as behaviour.
				sc, g, dm, day, err := w.load(uint64(s))
				if err != nil {
					return err
				}
				p := w.p
				p.Candidates, p.IdleBonusPerMin = int(c), b
				e, err := engine.New(g, sc, p, dm, day, uint64(s))
				if err != nil {
					return err
				}
				if err := e.Run(ctx, false); err != nil {
					return err
				}
				r := e.M.Result
				pw := r.Latency["pickup_wait"]
				fmt.Fprintf(tw, "%d\t%.0f\t%d\t%.3f\t%.2f\t%.0f\t%.0f\t%d\t\n", int(c), b, s, r.Fulfilment, r.OffersPerMatch,
					pw.P50Ms/1000, pw.P90Ms/1000, r.Counters["double_assignments"])
			}
		}
	}
	return tw.Flush()
}

func floats(s string) ([]float64, error) {
	var out []float64
	for part := range strings.SplitSeq(s, ",") {
		v, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func cmdV2(args []string) error {
	fs := flag.NewFlagSet("v2eval", flag.ExitOnError)
	in := fs.String("in", "", "recording from `fleetsim run -record` (required)")
	o := v2eval.DefaultOptions()
	window := fs.Duration("window", 3*time.Second, "batching window")
	fs.BoolVar(&o.BurstOnly, "burst-only", false, "compare only requests from burst events (dense areas)")
	fs.IntVar(&o.Candidates, "candidates", o.Candidates, "candidates per request")
	_ = fs.Parse(args)
	o.WindowMs = window.Milliseconds()
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	res, err := v2eval.Evaluate(f, o)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
	if res.MedianGainPc >= 10 {
		fmt.Println("S-04 rule: batching ≥ 10% better on median pickup ETA → batched matching v2 enters the Year 1 roadmap")
	}
	return nil
}

func cmdPOIs(args []string) error {
	fs := flag.NewFlagSet("pois", flag.ExitOnError)
	in := fs.String("in", "", "GeoJSON from osmium export (required)")
	out := fs.String("out", "-", "CSV output, - for stdout")
	_ = fs.Parse(args)
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	w := os.Stdout
	if *out != "-" {
		o, err := os.Create(*out)
		if err != nil {
			return err
		}
		defer o.Close()
		w = o
	}
	counts, err := demand.ConvertOSMPlaces(f, w)
	if err != nil {
		return err
	}
	log.Printf("places by kind: %v", counts)
	return nil
}
