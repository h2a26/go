package rails

import "testing"

func TestAddBusinessDays(t *testing.T) {
	hol := map[string]bool{"2026-12-25": true}
	for _, c := range []struct {
		day  string
		n    int
		want string
	}{
		{"2026-12-17", 1, "2026-12-18"}, // Thursday → Friday
		{"2026-12-18", 1, "2026-12-21"}, // Friday → Monday
		{"2026-12-19", 1, "2026-12-21"}, // Saturday → Monday
		{"2026-12-24", 1, "2026-12-28"}, // Thursday → Monday, past the holiday and the weekend
		{"2026-12-18", 3, "2026-12-23"},
		{"2026-12-18", 0, "2026-12-18"},
	} {
		if got := AddBusinessDays(c.day, c.n, hol); got != c.want {
			t.Errorf("%s + %d: %s, want %s", c.day, c.n, got, c.want)
		}
	}
}
