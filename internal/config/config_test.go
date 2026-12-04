package config

import (
	"strings"
	"testing"
	"time"
)

func TestEnv(t *testing.T) {
	e := FromMap(map[string]string{"A": "x", "N": "7", "B": "true", "D": "250ms", "L": "a, b,,c", "F": "0.75", "BAD": "nope", "BLANK": "  "})
	if e.String("A", "d") != "x" || e.String("MISSING", "d") != "d" || e.String("BLANK", "d") != "d" {
		t.Fatal("string")
	}
	if e.Int("N", 1) != 7 || !e.Bool("B", false) || e.Duration("D", 0) != 250*time.Millisecond || e.Float("F", 0) != 0.75 {
		t.Fatal("typed")
	}
	if l := e.List("L", nil); strings.Join(l, "|") != "a|b|c" {
		t.Fatal(l)
	}
	if e.Err() != nil {
		t.Fatal(e.Err())
	}
	e.Int("BAD", 0)
	e.Float("BAD", 0)
	e.Required("NOPE")
	if err := e.Err(); err == nil || !strings.Contains(err.Error(), "BAD") || !strings.Contains(err.Error(), "NOPE is required") {
		t.Fatalf("%v", err)
	}
}
