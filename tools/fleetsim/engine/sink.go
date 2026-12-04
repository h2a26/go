package engine

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
)

// Ping is one GPS fix from a simulated driver.
type Ping struct {
	DriverID string
	Seq      uint64
	Pos      geo.Point
	Heading  float64
	SpeedMps float64
	At       time.Time
	State    State
}

// Sink receives pings: a file for inspection, or Kafka for the location service (S-03).
type Sink interface {
	Ping(Ping) error
	Close() error
}

type nopSink struct{}

func (nopSink) Ping(Ping) error { return nil }
func (nopSink) Close() error    { return nil }

// NDJSONSink writes one JSON object per ping.
type NDJSONSink struct {
	w   *bufio.Writer
	c   io.Closer
	enc *json.Encoder
}

// NewNDJSONSink writes to w (closed on Close if it is an io.Closer).
func NewNDJSONSink(w io.Writer) *NDJSONSink {
	bw := bufio.NewWriterSize(w, 1<<20)
	s := &NDJSONSink{w: bw, enc: json.NewEncoder(bw)}
	if c, ok := w.(io.Closer); ok {
		s.c = c
	}
	return s
}

// Ping implements Sink.
func (s *NDJSONSink) Ping(p Ping) error {
	return s.enc.Encode(map[string]any{
		"driver_id": p.DriverID, "seq": p.Seq, "lat": p.Pos.Lat, "lng": p.Pos.Lng, "heading": int(p.Heading),
		"speed_mps": p.SpeedMps, "t": p.At.UnixMilli(), "state": p.State.String(),
	})
}

// Close flushes.
func (s *NDJSONSink) Close() error {
	if err := s.w.Flush(); err != nil {
		return err
	}
	if s.c != nil {
		return s.c.Close()
	}
	return nil
}

// Tee sends every ping to each sink in turn.
func Tee(sinks ...Sink) Sink { return tee(sinks) }

type tee []Sink

func (t tee) Ping(p Ping) error {
	for _, s := range t {
		if err := s.Ping(p); err != nil {
			return err
		}
	}
	return nil
}

func (t tee) Close() error {
	var errs []error
	for _, s := range t {
		errs = append(errs, s.Close())
	}
	return errors.Join(errs...)
}
