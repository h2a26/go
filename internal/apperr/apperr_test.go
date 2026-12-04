package apperr

import (
	"errors"
	"fmt"
	"testing"
)

func TestClassification(t *testing.T) {
	sentinel := New(FailedPrecondition, "ILLEGAL_TRANSITION", "")
	err := fmt.Errorf("start trip: %w", sentinel.With("trip is %s", "SEARCHING"))
	if !errors.Is(err, sentinel) || KindOf(err) != FailedPrecondition || ReasonOf(err) != "ILLEGAL_TRANSITION" {
		t.Fatal(err)
	}
	if err.Error() != "start trip: FAILED_PRECONDITION ILLEGAL_TRANSITION: trip is SEARCHING" {
		t.Fatal(err.Error())
	}
	if KindOf(errors.New("boom")) != Internal || ReasonOf(errors.New("x")) != "" {
		t.Fatal("plain errors are internal")
	}
	cause := errors.New("connection refused")
	if w := Wrap(Unavailable, "", cause); !errors.Is(w, cause) || KindOf(w) != Unavailable {
		t.Fatal(w)
	}
}
