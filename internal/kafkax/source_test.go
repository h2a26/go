package kafkax

import (
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/h2a26/go/internal/apperr"
)

// TM-22: a forged event (wrong source) is refused as Invalid, so it goes to the DLQ
// without retries and without being applied.
func TestCheckSource(t *testing.T) {
	rec := func(topic, src string) *kgo.Record {
		r := &kgo.Record{Topic: topic}
		SetHeader(r, HeaderSource, src)
		return r
	}
	if err := checkSource(rec("trip.trip.lifecycle.v1", "anyone")); err != nil {
		t.Fatalf("no policy: %v", err)
	}
	UseProducers(map[string][]string{"trip.trip.lifecycle.v1": {"trip"}})
	t.Cleanup(func() { producers.Store(nil) })
	if err := checkSource(rec("trip.trip.lifecycle.v1", "trip")); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*kgo.Record{rec("trip.trip.lifecycle.v1", "pricing"), rec("trip.trip.lifecycle.v1", ""), rec("unlisted.v1", "trip")} {
		if err := checkSource(r); apperr.KindOf(err) != apperr.Invalid || apperr.ReasonOf(err) != ReasonSourceNotAllowed {
			t.Fatalf("%s from %q: %v", r.Topic, Header(r, HeaderSource), err)
		}
	}
}
