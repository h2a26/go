package carpics

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestKeysMatchModelsJSON(t *testing.T) {
	b, err := os.ReadFile("../../design/cars/models.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Version int
		Colours map[string]string
		Models  []struct{ ID string }
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, x := range m.Models {
		ids = append(ids, x.ID)
	}
	if !slices.Equal(ids, Keys) || m.Version != Version {
		t.Fatalf("models.json v%d %v, carpics v%d %v", m.Version, ids, Version, Keys)
	}
	var colours []string
	for c := range m.Colours {
		colours = append(colours, c)
	}
	slices.Sort(colours)
	if got := slices.Sorted(slices.Values(Colours)); !slices.Equal(colours, got) {
		t.Fatalf("models.json colours %v, carpics %v", colours, got)
	}
}
