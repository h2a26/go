// Command searchbench measures place search for spike S-05: how often the right place is
// first or in the first three, and how long Photon takes. It uses the maps service's own
// client, so a change there is measured too.
//
//	go run ./services/maps/cmd/searchbench [-url http://localhost:2322] [-v] [searches.csv]
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/services/maps/internal/photon"
)

//go:embed searches.csv
var searches []byte

func main() {
	base := flag.String("url", "http://localhost:2322", "Photon")
	verbose := flag.Bool("v", false, "print every search that is not in the first three")
	flag.Parse()
	if err := run(*base, *verbose, flag.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type score struct{ n, first, three int }

func run(base string, verbose bool, file string) error {
	data := searches
	if file != "" {
		var err error
		if data, err = os.ReadFile(file); err != nil {
			return err
		}
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comment, r.FieldsPerRecord = '#', 5
	rows, err := r.ReadAll()
	if err != nil {
		return err
	}
	c, near := photon.NewClient(base, 4), geo.Point{Lat: 3.139, Lng: 101.6869} // a rider in central KL
	scores, order, took := map[string]*score{}, []string{}, []time.Duration{}
	for _, row := range rows {
		var v [3]float64
		for i := range v {
			if v[i], err = strconv.ParseFloat(row[i+2], 64); err != nil {
				return fmt.Errorf("%q: %w", row[1], err)
			}
		}
		lang := row[0]
		if lang != "ms" && lang != "zh" {
			lang = "en"
		}
		start := time.Now()
		ps, err := c.Search(context.Background(), row[1], &near, lang, 10)
		if err != nil {
			return err
		}
		took = append(took, time.Since(start))
		rank := slices.IndexFunc(ps, func(p photon.Place) bool {
			return geo.Distance(p.Point, geo.Point{Lat: v[0], Lng: v[1]}) <= v[2]
		})
		s := scores[row[0]]
		if s == nil {
			s = &score{}
			scores[row[0]], order = s, append(order, row[0])
		}
		s.n++
		if rank == 0 {
			s.first++
		}
		if rank >= 0 && rank < 3 {
			s.three++
		} else if verbose {
			got := "nothing"
			if len(ps) > 0 {
				got = ps[0].Name + " (" + ps[0].Address + ")"
			}
			fmt.Printf("  %s %q: place %d of %d; first is %s\n", row[0], row[1], rank+1, len(ps), got)
		}
	}
	for _, g := range order {
		s := scores[g]
		fmt.Printf("%-7s %3d searches  first %3d%%  first three %3d%%\n", g, s.n, 100*s.first/s.n, 100*s.three/s.n)
	}
	slices.Sort(took)
	fmt.Printf("Photon answers: median %d ms, p99 %d ms\n", took[len(took)/2].Milliseconds(), took[len(took)*99/100].Milliseconds())
	return nil
}
