package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/h2a26/go/tools/internal/valhalla"
)

// Tolls maps OSM ways to toll plazas, as the toll_plazas table does (maps TSD §3), and
// knows each plaza's charging system (pricing TSD toll_rates):
//
//   - OPEN: a flat toll at the plaza; each crossing is one charge, named by the plaza.
//   - CLOSED: entry and exit plazas of one network (PLUS-operated highways such as the
//     North–South Expressway, NKVE and ELITE). The driver crosses a plaza on entry and
//     another on exit and pays once for the pair; the charge is named "ENTRY>EXIT".
//
// Drives record tolls paid with the same names (Touch 'n Go statements show both
// plazas of a closed-system trip).
type Tolls struct {
	way    map[int64]string
	plazas map[string]plaza
}

type plaza struct {
	network string
	closed  bool
}

// loadTolls reads id,network,osm_way_ids[,system] with way IDs separated by semicolons
// and system OPEN (default) or CLOSED.
func loadTolls(path string) (*Tolls, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readTolls(f)
}

func readTolls(r io.Reader) (*Tolls, error) {
	cr := csv.NewReader(r)
	cr.Comment = '#'
	cr.FieldsPerRecord = -1
	recs, err := cr.ReadAll()
	if err != nil {
		return nil, err
	}
	t := &Tolls{way: map[int64]string{}, plazas: map[string]plaza{}}
	for i, rec := range recs {
		if i == 0 && rec[0] == "id" {
			continue
		}
		if len(rec) < 3 {
			return nil, fmt.Errorf("tolls line %d: want id,network,osm_way_ids[,system]", i+1)
		}
		p := plaza{network: rec[1]}
		if len(rec) > 3 {
			switch strings.ToUpper(strings.TrimSpace(rec[3])) {
			case "", "OPEN":
			case "CLOSED":
				p.closed = true
			default:
				return nil, fmt.Errorf("tolls line %d: system %q is not OPEN or CLOSED", i+1, rec[3])
			}
		}
		if old, dup := t.plazas[rec[0]]; dup && old != p {
			return nil, fmt.Errorf("tolls: plaza %s listed twice with different network or system", rec[0])
		}
		t.plazas[rec[0]] = p
		for w := range strings.SplitSeq(rec[2], ";") {
			id, err := strconv.ParseInt(strings.TrimSpace(w), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("tolls line %d: way id %q", i+1, w)
			}
			if other, dup := t.way[id]; dup && other != rec[0] {
				return nil, fmt.Errorf("tolls: way %d belongs to %s and %s", id, other, rec[0])
			}
			t.way[id] = rec[0]
		}
	}
	return t, nil
}

// crossings appends the plazas the matched edges pass, in order. A plaza counts once per
// pass: consecutive edges on the same plaza (several ways, or a chunk boundary) are one.
func (t *Tolls) crossings(acc []string, edges []valhalla.Edge) []string {
	for _, e := range edges {
		p, ok := t.way[e.WayID]
		if !ok {
			continue
		}
		if n := len(acc); n > 0 && acc[n-1] == p {
			continue
		}
		acc = append(acc, p)
	}
	return acc
}

// charges turns plaza crossings into the tolls a driver pays: open plazas one each,
// closed-system plazas paired entry>exit within their network. An entry with no exit
// (the drive ended on the highway) is reported as "ENTRY>?" and never matches a payment.
func (t *Tolls) charges(crossed []string) []string {
	var out []string
	entry := map[string]string{} // network → entry plaza of the open ticket
	for _, id := range crossed {
		p := t.plazas[id]
		if !p.closed {
			out = append(out, id)
			continue
		}
		if in, ok := entry[p.network]; ok {
			out = append(out, in+">"+id)
			delete(entry, p.network)
			continue
		}
		entry[p.network] = id
	}
	for _, id := range crossed { // unpaired entries, in crossing order
		if in, ok := entry[t.plazas[id].network]; ok && in == id {
			out = append(out, id+">?")
			delete(entry, t.plazas[id].network)
		}
	}
	return out
}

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
