package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/h2a26/go/internal/apperr"
)

// ReasonNameInvalid is a name that UpdateProfile does not take.
const ReasonNameInvalid = "NAME_INVALID"

// MaxName is the longest name, in characters.
const MaxName = 40

// Name is what a driver calls out at the kerb (identity TSD §5.9), as typed but for spaces. It has no
// digits, so it cannot carry a phone number.
func Name(typed string) (string, error) {
	n := strings.Join(strings.Fields(typed), " ")
	letter := false
	for _, r := range n {
		switch {
		case unicode.IsLetter(r):
			letter = true
		case unicode.IsMark(r), strings.ContainsRune(" '’-.@/", r):
		default:
			return "", apperr.New(apperr.Invalid, ReasonNameInvalid, "a name has letters only")
		}
	}
	if !letter || utf8.RuneCountInString(n) > MaxName {
		return "", apperr.New(apperr.Invalid, ReasonNameInvalid, "a name has 1 to 40 characters")
	}
	return n, nil
}
