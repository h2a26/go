package clock

import (
	"testing"
	"time"
)

// A time that Postgres stored and gave back equals the one an answer already carried.
func TestTimesAreAsFineAsPostgresKeepsThem(t *testing.T) {
	for range 100 {
		if n := (System{}).Now(); n.Nanosecond()%1000 != 0 || n.Location() != time.UTC {
			t.Fatalf("%v", n)
		}
	}
	f := NewFake(time.Date(2027, 1, 1, 8, 0, 0, 123_456_789, time.FixedZone("MYT", 8*3600)))
	if n := f.Now(); n.Nanosecond() != 123_456_000 || n.Hour() != 0 {
		t.Fatalf("%v", n)
	}
}
