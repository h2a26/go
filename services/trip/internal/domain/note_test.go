package domain

import (
	"strings"
	"testing"
)

func TestNote(t *testing.T) {
	for typed, want := range map[string]string{
		"": "", "  \n ": "", "I'm by the guardhouse,\r\n  blue shirt ": "I'm by the guardhouse, blue shirt",
		"Lobby 2\x07": "Lobby 2", strings.Repeat("门", MaxNote): strings.Repeat("门", MaxNote),
	} {
		if got, err := Note(typed); err != nil || got != want {
			t.Errorf("%q: %q %v", typed, got, err)
		}
	}
	if got, err := Note(strings.Repeat("a", MaxNote+1)); err == nil {
		t.Errorf("too long, but taken: %q", got)
	}
}

// The note is for finding each other, so the driver has it from accepting until the trip starts.
func TestNoteNow(t *testing.T) {
	for _, s := range []State{Searching, DriverAssigned, DriverArrived, OnTrip, CompletedPendingFare, Completed, NoShow, CancelledByRider} {
		want := ""
		if s == DriverAssigned || s == DriverArrived {
			want = "blue shirt"
		}
		if got := (&Trip{State: s, Note: "blue shirt"}).NoteNow(); got != want {
			t.Errorf("%s: %q", s, got)
		}
	}
}
