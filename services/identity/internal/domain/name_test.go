package domain

import (
	"strings"
	"testing"
)

func TestName(t *testing.T) {
	for typed, want := range map[string]string{
		"Mei Ling": "Mei Ling", "  Mei \n  Ling ": "Mei Ling", "Aisyah @ Ecah": "Aisyah @ Ecah",
		"Kumar a/l Raju": "Kumar a/l Raju", "Siti Nur-Ain": "Siti Nur-Ain", "D’Cruz Jr.": "D’Cruz Jr.",
		"美玲": "美玲", "மீனா": "மீனா", "José": "José", "J": "J",
		strings.Repeat("玲", MaxName): strings.Repeat("玲", MaxName),
	} {
		if got, err := Name(typed); err != nil || got != want {
			t.Errorf("%q: %q %v", typed, got, err)
		}
	}
	for _, typed := range []string{"", "   ", "...", "012-345 6789", "Ali 0123456789", "٠١٢", "Ali <b>", "Ali 😀", "a\x00b",
		"Ali\u202eila", strings.Repeat("a", MaxName+1)} {
		if got, err := Name(typed); err == nil {
			t.Errorf("%q was taken as %q", typed, got)
		}
	}
}
