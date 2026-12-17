package domain

import (
	"slices"
	"strings"
	"unicode"
)

// nameConnectors are the words a Malaysian name may carry or drop between the IC and a
// bank's records: bin, binti and their short forms, a/l and a/p, and "@" for an alias.
var nameConnectors = map[string]bool{"BIN": true, "BINTI": true, "BN": true, "BT": true, "BTE": true,
	"AL": true, "AP": true, "A/L": true, "A/P": true, "@": true}

// nameWords are a name's words, upper-cased, with punctuation dropped and the connectors
// removed, sorted.
func nameWords(s string) []string {
	var words []string
	for _, w := range strings.Fields(strings.ToUpper(strings.ReplaceAll(s, "@", " @ "))) {
		if nameConnectors[w] {
			continue
		}
		w = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, w)
		if w != "" && !nameConnectors[w] {
			words = append(words, w)
		}
	}
	slices.Sort(words)
	return words
}

// SameName reports whether a bank's account-holder name is the driver's legal name
// (PAY-BR-27): case, punctuation, spacing, word order and the connectors are ignored,
// and every other word must be there.
func SameName(legal, holder string) bool {
	a, b := nameWords(legal), nameWords(holder)
	return len(a) > 0 && slices.Equal(a, b)
}
