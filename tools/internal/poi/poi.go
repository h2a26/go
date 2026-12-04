// Package poi loads weighted demand points and draws random locations around them.
package poi

import (
	"bufio"
	"encoding/csv"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"

	"github.com/h2a26/go/tools/internal/geo"
)

// POI is a weighted demand point.
type POI struct {
	Name   string
	P      geo.Point
	Weight float64
}

// Read reads a CSV of name,lat,lng,weight; lines starting with # are comments.
func Read(path string) ([]POI, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	recs, err := csv.NewReader(strings.NewReader(strings.Join(lines, "\n"))).ReadAll()
	if err != nil {
		return nil, err
	}
	var out []POI
	for i, r := range recs {
		if i == 0 && r[0] == "name" {
			continue
		}
		if len(r) < 4 {
			return nil, fmt.Errorf("%s:%d: want name,lat,lng,weight", path, i+1)
		}
		lat, e1 := strconv.ParseFloat(r[1], 64)
		lng, e2 := strconv.ParseFloat(r[2], 64)
		w, e3 := strconv.ParseFloat(r[3], 64)
		if e1 != nil || e2 != nil || e3 != nil || w <= 0 {
			return nil, fmt.Errorf("%s:%d: bad number", path, i+1)
		}
		out = append(out, POI{Name: r[0], P: geo.Point{Lat: lat, Lng: lng}, Weight: w})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no POIs", path)
	}
	return out, nil
}

// Picker draws POIs in proportion to their weight.
type Picker struct {
	pois []POI
	cum  []float64
	r    *rand.Rand
}

// NewPicker returns a weighted picker.
func NewPicker(pois []POI, r *rand.Rand) *Picker {
	p := &Picker{pois: pois, r: r}
	var s float64
	for _, x := range pois {
		s += x.Weight
		p.cum = append(p.cum, s)
	}
	return p
}

// Pick returns a POI.
func (p *Picker) Pick() POI {
	x := p.r.Float64() * p.cum[len(p.cum)-1]
	for i, c := range p.cum {
		if x < c {
			return p.pois[i]
		}
	}
	return p.pois[len(p.pois)-1]
}

// InDisc returns a uniformly random point within radiusM of c.
func InDisc(c geo.Point, radiusM float64, r *rand.Rand) geo.Point {
	return geo.Offset(c, r.Float64()*360, radiusM*math.Sqrt(r.Float64()))
}
