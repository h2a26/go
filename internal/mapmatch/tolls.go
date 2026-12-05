package mapmatch

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/h2a26/go/internal/valhalla"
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

// ReadTolls reads id,network,osm_way_ids[,system] lines (a header line starting with id
// and # comments are skipped), way IDs separated by semicolons, system OPEN (default) or
// CLOSED.
func ReadTolls(r io.Reader) (*Tolls, error) {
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
		var ways []int64
		for w := range strings.SplitSeq(rec[2], ";") {
			id, err := strconv.ParseInt(strings.TrimSpace(w), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("tolls line %d: way id %q", i+1, w)
			}
			ways = append(ways, id)
		}
		if err := t.add(rec[0], p, ways); err != nil {
			return nil, err
		}
	}
	return t, nil
}

type crossing struct {
	plaza string
	at    time.Time
}

// NewTolls builds the way index from plazas: OSM ways, network and system per plaza.
func NewTolls(plazas []Plaza) (*Tolls, error) {
	t := &Tolls{way: map[int64]string{}, plazas: map[string]plaza{}}
	for _, p := range plazas {
		if err := t.add(p.ID, plaza{network: p.Network, closed: p.Closed}, p.WayIDs); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// Plaza is one toll plaza as the toll_plazas table has it.
type Plaza struct {
	ID, Network string
	Closed      bool
	WayIDs      []int64
}

func (t *Tolls) add(id string, p plaza, ways []int64) error {
	if old, dup := t.plazas[id]; dup && old != p {
		return fmt.Errorf("tolls: plaza %s listed twice with different network or system", id)
	}
	t.plazas[id] = p
	for _, w := range ways {
		if other, dup := t.way[w]; dup && other != id {
			return fmt.Errorf("tolls: way %d belongs to %s and %s", w, other, id)
		}
		t.way[w] = id
	}
	return nil
}

// crossings appends the plazas the matched edges pass, in order, with the time the trace
// reached each. A plaza counts once per pass: consecutive edges on the same plaza (several
// ways, or a chunk boundary) are one.
func (t *Tolls) crossings(acc []crossing, edges []valhalla.Edge, at []time.Time) []crossing {
	for i, e := range edges {
		p, ok := t.way[e.WayID]
		if !ok {
			continue
		}
		if n := len(acc); n > 0 && acc[n-1].plaza == p {
			continue
		}
		acc = append(acc, crossing{p, at[i]})
	}
	return acc
}

// Charges are the tolls along a route's edges (no times): what a quote expects to pay.
// An entry with no exit is left out.
func (t *Tolls) Charges(edges []valhalla.Edge) []Charge {
	at := make([]time.Time, len(edges))
	var out []Charge
	for _, c := range t.charges(t.crossings(nil, edges, at)) {
		if !c.Unpaired() {
			out = append(out, c)
		}
	}
	return out
}

// Empty reports whether no plaza is known.
func (t *Tolls) Empty() bool { return t == nil || len(t.plazas) == 0 }

// Charge is one toll a driver pays: an open plaza (Exit empty), or a closed-system entry
// and exit pair. Exit "?" is an entry with no exit (the trace ended on the highway),
// which is never charged.
type Charge struct {
	Entry, Exit string
	At          time.Time // the crossing that completes the charge
}

// Unpaired is an entry with no exit.
func (c Charge) Unpaired() bool { return c.Exit == "?" }

// String is the charge as a Touch 'n Go statement names it: "A", or "ENTRY>EXIT".
func (c Charge) String() string {
	if c.Exit == "" {
		return c.Entry
	}
	return c.Entry + ">" + c.Exit
}

// charges turns plaza crossings into the tolls a driver pays: open plazas one each,
// closed-system plazas paired entry>exit within their network. An entry with no exit is
// reported unpaired, after the others.
func (t *Tolls) charges(crossed []crossing) []Charge {
	var out []Charge
	entry := map[string]string{} // network → entry plaza of the open ticket
	for _, c := range crossed {
		p := t.plazas[c.plaza]
		if !p.closed {
			out = append(out, Charge{Entry: c.plaza, At: c.at})
			continue
		}
		if in, ok := entry[p.network]; ok {
			out = append(out, Charge{Entry: in, Exit: c.plaza, At: c.at})
			delete(entry, p.network)
			continue
		}
		entry[p.network] = c.plaza
	}
	for _, c := range crossed { // unpaired entries, in crossing order
		if in, ok := entry[t.plazas[c.plaza].network]; ok && in == c.plaza {
			out = append(out, Charge{Entry: c.plaza, Exit: "?", At: c.at})
			delete(entry, t.plazas[c.plaza].network)
		}
	}
	return out
}
