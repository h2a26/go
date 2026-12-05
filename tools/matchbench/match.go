package main

import (
	"context"

	"github.com/h2a26/go/internal/mapmatch"
	"github.com/h2a26/go/internal/valhalla"
	"github.com/h2a26/go/tools/internal/trace"
)

// Params are mapmatch's: the bench calibrates the code the maps service bills with.
type Params = mapmatch.Params

// DefaultParams returns the TSD values.
func DefaultParams() Params { return mapmatch.DefaultParams() }

// Outcome is mapmatch's, with the charges named as a Touch 'n Go statement names them.
type Outcome struct {
	mapmatch.Outcome
	Tolls []string
}

// match runs MatchTrace (maps TSD §5.4) on one trace.
func match(ctx context.Context, c *valhalla.Client, raw []trace.Point, p Params, tolls *Tolls) Outcome {
	o := Outcome{Outcome: mapmatch.Match(ctx, c, raw, p, tolls)}
	for _, ch := range o.Charges {
		o.Tolls = append(o.Tolls, ch.String())
	}
	return o
}
