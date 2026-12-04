package engine

import (
	"bufio"
	"encoding/json"
	"io"
	"time"
)

// Recorder writes what the batched-matching (v2) evaluator needs: every request, every
// v1 assignment, and snapshots of matchable (available or offered) drivers (S-04 E5).
type Recorder struct {
	w     *bufio.Writer
	enc   *json.Encoder
	every time.Duration
	next  time.Time
	err   error
}

// RecEvent is one line of a recording.
type RecEvent struct {
	Type    string       `json:"type"` // req, assign, avail
	T       int64        `json:"t"`    // unix ms, simulated
	Req     int32        `json:"req,omitempty"`
	Driver  int32        `json:"driver,omitempty"`
	Lat     float64      `json:"lat,omitempty"`
	Lng     float64      `json:"lng,omitempty"`
	Burst   bool         `json:"burst,omitempty"`
	EstS    float64      `json:"est_s,omitempty"`
	SF      float64      `json:"sf,omitempty"`      // traffic speed factor in force
	Drivers [][3]float64 `json:"drivers,omitempty"` // id, lat, lng
}

// NewRecorder snapshots available drivers every `every`.
func NewRecorder(w io.Writer, every time.Duration) *Recorder {
	bw := bufio.NewWriterSize(w, 1<<20)
	return &Recorder{w: bw, enc: json.NewEncoder(bw), every: every}
}

func (r *Recorder) put(ev RecEvent) {
	if r.err == nil {
		r.err = r.enc.Encode(ev)
	}
}

func (r *Recorder) request(q *Request) {
	r.put(RecEvent{Type: "req", T: q.Created.UnixMilli(), Req: q.ID, Lat: q.Pickup.Lat, Lng: q.Pickup.Lng, Burst: q.Burst})
}

func (r *Recorder) assign(now time.Time, q *Request, d *Driver, estS float64) {
	r.put(RecEvent{Type: "assign", T: now.UnixMilli(), Req: q.ID, Driver: d.ID, EstS: estS})
}

func (r *Recorder) snapshot(e *Engine) error {
	if e.now.Before(r.next) {
		return r.err
	}
	r.next = e.now.Add(r.every)
	ev := RecEvent{Type: "avail", T: e.now.UnixMilli(), SF: e.sf}
	// Offered drivers are included: a batched matcher deciding at this moment could use them.
	for _, d := range e.drivers {
		if d.State == Available || d.State == Offered {
			ev.Drivers = append(ev.Drivers, [3]float64{float64(d.ID), d.Pos.Lat, d.Pos.Lng})
		}
	}
	r.put(ev)
	return r.err
}

// Flush writes buffered events.
func (r *Recorder) Flush() error {
	if r.err != nil {
		return r.err
	}
	return r.w.Flush()
}
