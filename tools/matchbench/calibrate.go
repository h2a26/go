package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
)

// Row is one line of the run output.
type Row struct {
	Drive, Variant, Status       string
	TruthKm, MatchedKm, RawKm    float64
	ErrPct, Confidence           float64
	Closeness, NearShare, GapPen float64
	TollsPaid, TollsDetected     []string
}

var header = []string{"drive", "variant", "status", "truth_km", "matched_km", "raw_km", "err_pct", "confidence", "closeness", "near_share", "gap_penalty", "tolls_paid", "tolls_detected"}

func writeRows(w io.Writer, rows []Row) error {
	cw := csv.NewWriter(w)
	_ = cw.Write(header)
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 4, 64) }
	for _, r := range rows {
		_ = cw.Write([]string{r.Drive, r.Variant, r.Status, f(r.TruthKm), f(r.MatchedKm), f(r.RawKm), f(r.ErrPct), f(r.Confidence),
			f(r.Closeness), f(r.NearShare), f(r.GapPen), strings.Join(r.TollsPaid, ";"), strings.Join(r.TollsDetected, ";")})
	}
	cw.Flush()
	return cw.Error()
}

func readRows(r io.Reader) ([]Row, error) {
	recs, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	var out []Row
	for i, rec := range recs {
		if i == 0 {
			continue
		}
		if len(rec) != len(header) {
			return nil, fmt.Errorf("line %d: want %d columns", i+1, len(header))
		}
		var v [8]float64
		for j := range v {
			if v[j], err = strconv.ParseFloat(rec[3+j], 64); err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
		}
		out = append(out, Row{rec[0], rec[1], rec[2], v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7], split(rec[11]), split(rec[12])})
	}
	return out, nil
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ";")
}

// Calibration is the result of the S-02 §3.3 rule.
type Calibration struct {
	Threshold     float64 // lowest confidence where ≥ Share of rows above it are within TolPct
	Found         bool
	OriginalBelow float64 // share of unmodified drives below the threshold (they pay the upfront fare)
	MedianAbsErr  float64 // unmodified drives (criterion 5)
	P95AbsErr     float64
	Originals     int
	Buckets       []Bucket
	Tolls         TollScore // unmodified drives that matched (criterion 6)
}

// Bucket is one row of the calibration curve.
type Bucket struct {
	From, To  float64
	N         int
	WithinTol float64
}

// calibrate picks PRC-P-17. A threshold qualifies only if every threshold at or above it
// also meets the share with at least minN rows, so a lucky dip in the curve is not chosen.
func calibrate(rows []Row, tolPct, share float64, minN int) Calibration {
	var c Calibration
	var scored []Row
	var origErr []float64
	for _, r := range rows {
		if r.Variant == "original" {
			c.Originals++
			if r.Status == "ok" {
				origErr = append(origErr, math.Abs(r.ErrPct))
				ts := scoreTolls(r.TollsPaid, r.TollsDetected)
				c.Tolls.Paid += ts.Paid
				c.Tolls.Detected += ts.Detected
				c.Tolls.Matched += ts.Matched
			}
		}
		if r.Status == "ok" {
			scored = append(scored, r)
		}
	}
	sort.Float64s(origErr)
	if n := len(origErr); n > 0 {
		c.MedianAbsErr = origErr[n/2]
		c.P95AbsErr = origErr[min(n-1, int(math.Ceil(0.95*float64(n)))-1)]
	}
	// Walk thresholds from the top down; suffix counts give the share above each one.
	sort.Slice(scored, func(i, j int) bool { return scored[i].Confidence > scored[j].Confidence })
	within := 0
	for i, r := range scored {
		if math.Abs(r.ErrPct) <= tolPct {
			within++
		}
		n := i + 1
		if i+1 < len(scored) && scored[i+1].Confidence == r.Confidence {
			continue // evaluate once per distinct confidence
		}
		if n < minN {
			continue
		}
		if float64(within)/float64(n) < share {
			break // the rule must hold for every threshold above the chosen one
		}
		c.Threshold, c.Found = r.Confidence, true
	}
	if c.Found {
		below := 0
		for _, r := range rows {
			if r.Variant == "original" && (r.Status != "ok" || r.Confidence < c.Threshold) {
				below++
			}
		}
		if c.Originals > 0 {
			c.OriginalBelow = float64(below) / float64(c.Originals)
		}
	}
	for k := range 10 {
		b := Bucket{From: float64(k) / 10, To: float64(k+1) / 10}
		in := 0
		for _, r := range scored {
			if r.Confidence >= b.From && (r.Confidence < b.To || (k == 9 && r.Confidence <= 1)) {
				b.N++
				if math.Abs(r.ErrPct) <= tolPct {
					in++
				}
			}
		}
		if b.N > 0 {
			b.WithinTol = float64(in) / float64(b.N)
		}
		c.Buckets = append(c.Buckets, b)
	}
	return c
}

func printCalibration(w io.Writer, c Calibration, tolPct, share float64) {
	fmt.Fprintf(w, "Unmodified drives: %d  median |error| %.2f%%  p95 |error| %.2f%%  (criterion 5: < 2%% and < 5%%)\n",
		c.Originals, c.MedianAbsErr, c.P95AbsErr)
	if c.Tolls.Paid > 0 || c.Tolls.Detected > 0 {
		fmt.Fprintf(w, "Tolls: %d of %d paid detected (%.1f%%), %d detected but not paid  (criterion 6: ≥ 99%% and 0)\n",
			c.Tolls.Matched, c.Tolls.Paid, 100*c.Tolls.Rate(), c.Tolls.Extra())
	}
	if c.Found {
		fmt.Fprintf(w, "PRC-P-17 = %.3f: at or above it, ≥ %.0f%% of traces are within %.1f%% of truth\n", c.Threshold, share*100, tolPct)
		fmt.Fprintf(w, "Unmodified drives below it (pay the upfront fare): %.1f%%  (criterion 7: ≤ 5%%)\n", c.OriginalBelow*100)
	} else {
		fmt.Fprintln(w, "No threshold meets the rule: matching is not reliable enough at any confidence")
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintf(tw, "confidence\ttraces\twithin %.1f%%\t\n", tolPct)
	for _, b := range c.Buckets {
		fmt.Fprintf(tw, "%.1f–%.1f\t%d\t%.1f%%\t\n", b.From, b.To, b.N, b.WithinTol*100)
	}
	tw.Flush()
}
