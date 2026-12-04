// Command routebench replays Valhalla request mixes at fixed rates and reports latency
// per stage (spike S-02 §3.1). Load is open-loop: latency counts from the scheduled start,
// so a saturated pool shows up as latency, not as a silently lower request rate.
//
//	routebench gen  -pois testdata/kl_pois.csv -matrix 2000 -route 2000 -out reqs.ndjson
//	routebench gen  -pois pois.csv -traces 200 -target http://valhalla:8002 -out traces.ndjson
//	routebench run  -requests reqs.ndjson -target http://valhalla:8002 -matrix 100:60s,200:60s,400:60s
//	routebench run  -requests all.ndjson -target http://routing:8002 -trace-target http://matching:8002 \
//	                -matrix 1200:10m -route 1100:10m -trace 100:10m -out mixed.json
//	routebench fake -addr :8002
//
// CPU per pod is not measured here; read it from Container Insights or Prometheus for the
// same window and divide the achieved rate by it (calls/s per vCPU).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/h2a26/go/tools/internal/poi"
	"github.com/h2a26/go/tools/internal/rate"
	"github.com/h2a26/go/tools/internal/valhallafake"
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
	case "gen":
		err = cmdGen(ctx, os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "fake":
		err = cmdFake(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Fatal("routebench: ", err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: routebench gen|run|fake [flags]  (routebench <cmd> -h for flags)")
	os.Exit(2)
}

func cmdGen(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gen", flag.ExitOnError)
	pois := fs.String("pois", "", "CSV of name,lat,lng,weight (required)")
	out := fs.String("out", "-", "output NDJSON file, - for stdout")
	var o genOpts
	fs.IntVar(&o.matrix, "matrix", 0, "number of 1×N matrix requests")
	fs.IntVar(&o.candidates, "candidates", 50, "targets per matrix request")
	fs.Float64Var(&o.radiusM, "radius", 3000, "candidate radius around the pickup, metres")
	fs.IntVar(&o.route, "route", 0, "number of route requests with depart_at")
	fs.IntVar(&o.traces, "traces", 0, "number of traces (needs -target)")
	fs.Float64Var(&o.traceMinutes, "trace-minutes", 20, "trace length in minutes (1 point / 2 s)")
	fs.StringVar(&o.target, "target", "", "Valhalla base URL used to get road shapes for traces")
	fs.StringVar(&o.costing, "costing", "auto", "auto or motorcycle")
	fs.Uint64Var(&o.seed, "seed", 1, "random seed (same seed, same request set)")
	_ = fs.Parse(args)
	if *pois == "" {
		return fmt.Errorf("gen: -pois is required")
	}
	p, err := poi.Read(*pois)
	if err != nil {
		return err
	}
	if len(p) < 2 {
		return fmt.Errorf("gen: need at least 2 POIs to make origin-destination pairs")
	}
	w := os.Stdout
	if *out != "-" {
		f, err := os.Create(*out)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	return generate(ctx, p, o, w)
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	reqFile := fs.String("requests", "", "request set from `routebench gen` (required)")
	target := fs.String("target", "http://localhost:8002", "routing pool base URL")
	traceTarget := fs.String("trace-target", "", "matching pool base URL (default: -target)")
	matrix := fs.String("matrix", "", "matrix stages, e.g. 100:60s,200:60s")
	route := fs.String("route", "", "route stages")
	traceS := fs.String("trace", "", "trace stages")
	timeout := fs.Duration("timeout", 5*time.Second, "per-request timeout")
	inflight := fs.Int("max-inflight", 2000, "cap on concurrent requests per kind")
	conns := fs.Int("conns", 256, "HTTP connections per kind")
	out := fs.String("out", "", "write JSON results here")
	note := fs.String("note", "", "free text stored in the results (instance type, tile version, ...)")
	_ = fs.Parse(args)
	if *reqFile == "" {
		return fmt.Errorf("run: -requests is required")
	}
	if *traceTarget == "" {
		*traceTarget = *target
	}
	var loads []Load
	for _, k := range []struct{ kind, stages, target string }{
		{"matrix", *matrix, *target}, {"route", *route, *target}, {"trace", *traceS, *traceTarget},
	} {
		if k.stages == "" {
			continue
		}
		st, err := rate.ParseStages(k.stages)
		if err != nil {
			return fmt.Errorf("-%s: %w", k.kind, err)
		}
		loads = append(loads, Load{Kind: k.kind, Target: k.target, Stages: st})
	}
	if len(loads) == 0 {
		return fmt.Errorf("run: give at least one of -matrix, -route, -trace")
	}
	reqs, err := readRequests(*reqFile)
	if err != nil {
		return err
	}
	res := Results{StartedAt: time.Now().UTC(), Note: *note}
	res.Stages, err = runLoads(ctx, loads, reqs, *timeout, *inflight, *conns, os.Stderr)
	if err != nil {
		return err
	}
	printTable(os.Stdout, res.Stages)
	if *out != "" {
		b, _ := json.MarshalIndent(res, "", "  ")
		return os.WriteFile(*out, b, 0o644)
	}
	return nil
}

func cmdFake(args []string) error {
	fs := flag.NewFlagSet("fake", flag.ExitOnError)
	addr := fs.String("addr", ":8002", "listen address")
	lat := fs.Duration("latency", 5*time.Millisecond, "added latency per request")
	_ = fs.Parse(args)
	log.Printf("fake Valhalla on %s (straight-line answers, %v latency)", *addr, *lat)
	srv := &http.Server{Addr: *addr, Handler: &valhallafake.Server{Latency: func(string) time.Duration { return *lat }}, ReadHeaderTimeout: 5 * time.Second}
	return srv.ListenAndServe()
}
