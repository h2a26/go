package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/h2a26/go/internal/apperr"
)

// MaxNote is the longest note for the driver, in characters (RID-FR-11).
const MaxNote = 100

// Note is what the rider typed for the driver, as one line (trip TSD §5.10).
func Note(typed string) (string, error) {
	n := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, typed)
	n = strings.Join(strings.Fields(n), " ")
	if !utf8.ValidString(n) || utf8.RuneCountInString(n) > MaxNote {
		return "", apperr.New(apperr.Invalid, "", "a note has at most 100 characters")
	}
	return n, nil
}

// NoteNow is the note while it helps the two to find each other: until the trip starts.
func (t *Trip) NoteNow() string {
	if t.State == DriverAssigned || t.State == DriverArrived {
		return t.Note
	}
	return ""
}
