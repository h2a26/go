package domain

import (
	"testing"
	"time"
)

func TestNight(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 17, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		t        time.Time
		from, to string
		want     bool
	}{
		{at(22, 0), "22:00", "06:00", true},
		{at(3, 0), "22:00", "06:00", true},
		{at(6, 0), "22:00", "06:00", false},
		{at(21, 59), "22:00", "06:00", false},
		{at(13, 0), "12:00", "14:00", true},
		{at(14, 0), "12:00", "14:00", false},
		{at(1, 0), "bad", "06:00", false},
	} {
		if got := Night(c.t, c.from, c.to); got != c.want {
			t.Errorf("%s in [%s, %s): %v", c.t.Format("15:04"), c.from, c.to, got)
		}
	}
}
