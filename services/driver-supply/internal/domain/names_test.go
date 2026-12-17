package domain

import "testing"

func TestSameName(t *testing.T) {
	for _, c := range []struct {
		legal, holder string
		want          bool
	}{
		{"Aminah binti Ali", "AMINAH BINTI ALI", true},
		{"Aminah binti Ali", "Aminah Ali", true},
		{"Aminah binti Ali", "ALI AMINAH", true},
		{"Muhammad Faiz bin Abdullah", "MUHAMMAD FAIZ BN. ABDULLAH", true},
		{"Rajesh a/l Kumar", "RAJESH A/L KUMAR", true},
		{"Rajesh a/l Kumar", "Rajesh AL Kumar", true},
		{"Tan Wei Ming @ Jason", "TAN WEI MING JASON", true},
		{"Aminah binti Ali", "AMINAH BINTI ALI HASSAN", false},
		{"Aminah binti Ali", "AMINAH", false},
		{"Tan Wei Ming", "Tan Wei Meng", false},
		{"", "", false},
		{"bin", "binti", false},
	} {
		if got := SameName(c.legal, c.holder); got != c.want {
			t.Errorf("SameName(%q, %q) = %v, want %v", c.legal, c.holder, got, c.want)
		}
	}
}
