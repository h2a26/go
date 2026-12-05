package main

import (
	"io"
	"os"

	"github.com/h2a26/go/internal/mapmatch"
)

// Tolls maps OSM ways to toll plazas, as the toll_plazas table does (maps TSD §3), and
// knows each plaza's charging system: open plazas charge once each; closed-system plazas
// (PLUS-operated highways such as the North–South Expressway, NKVE and ELITE) charge once
// per entry and exit pair, named "ENTRY>EXIT". Drives record tolls paid with the same names.
type Tolls = mapmatch.Tolls

// loadTolls reads a toll file: id,network,osm_way_ids[,system].
func loadTolls(path string) (*Tolls, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readTolls(f)
}

func readTolls(r io.Reader) (*Tolls, error) { return mapmatch.ReadTolls(r) }

// TollScore compares detected charges with tolls actually paid (criterion 6).
type TollScore struct {
	Paid, Detected, Matched int
}

// Rate is the share of paid tolls that were detected.
func (s TollScore) Rate() float64 {
	if s.Paid == 0 {
		return 1
	}
	return float64(s.Matched) / float64(s.Paid)
}

// Extra counts detected tolls that were never paid (must be 0: a rider would be charged).
func (s TollScore) Extra() int { return s.Detected - s.Matched }

func scoreTolls(paid, detected []string) TollScore {
	left := map[string]int{}
	for _, p := range paid {
		left[p]++
	}
	s := TollScore{Paid: len(paid), Detected: len(detected)}
	for _, d := range detected {
		if left[d] > 0 {
			left[d]--
			s.Matched++
		}
	}
	return s
}
