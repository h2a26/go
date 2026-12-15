package domain

import (
	"slices"
	"testing"

	"github.com/h2a26/go/internal/svctypes"
)

func TestCatalog(t *testing.T) {
	c, p, reg := DefaultCatalog(), DefaultParams(), svctypes.Default()
	if err := c.Validate(p); err != nil {
		t.Fatal(err)
	}
	cc, ok := c.Offered("KUL", p.Cities["KUL"], reg)
	if !ok || cc.Default != "car" || len(cc.Types) != 3 || cc.Types[0].Names.In("zh") != "Just Go" || cc.Types[0].Family != "standard" {
		t.Fatalf("offered: %+v", cc)
	}
	// A type the city stops quoting drops out of the list.
	city := p.Cities["KUL"]
	city.Tiers = []string{"car_xl"}
	cc, _ = c.Offered("KUL", city, reg)
	if len(cc.Types) != 1 || cc.Default != "car_xl" {
		t.Fatalf("not offered: %+v", cc)
	}
	// A type retired in the registry drops out without a catalog change (SVC-BR-09).
	retired := svctypes.Default()
	retired.Types[1].Retired = true
	cc, _ = c.Offered("KUL", p.Cities["KUL"], retired)
	if len(cc.Types) != 2 || slices.ContainsFunc(cc.Types, func(t TypeDisplay) bool { return t.ID == "car_plus" }) {
		t.Fatalf("retired still offered: %+v", cc)
	}
	if c.CheckTypes(retired) == nil || c.CheckTypes(reg) != nil {
		t.Error("a proposal offering a retired type was accepted")
	}
	for name, mut := range map[string]func(*Catalog){
		"unknown picture":  func(c *Catalog) { c.Cities["KUL"].Types[1].Pictured[2] = "lambo" },
		"lead not shown":   func(c *Catalog) { c.Cities["KUL"].Types[0].Lead = "honda-civic" },
		"no fare table":    func(c *Catalog) { c.Cities["PEN"] = c.Cities["KUL"] },
		"default missing":  func(c *Catalog) { k := c.Cities["KUL"]; k.Default = "bike"; c.Cities["KUL"] = k },
		"duplicate":        func(c *Catalog) { k := c.Cities["KUL"]; k.Types = append(k.Types, k.Types[0]); c.Cities["KUL"] = k },
		"missing language": func(c *Catalog) { c.Cities["KUL"].Types[2].Names = Text{"ms": "x"} },
	} {
		bad := DefaultCatalog()
		mut(&bad)
		if bad.Validate(p) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	vip := DefaultCatalog()
	vip.Cities["KUL"].Types[0].ID = "car_vip"
	if vip.CheckTypes(reg) == nil {
		t.Error("unknown id: accepted")
	}
	if got := DefaultCatalog().Cities["KUL"].Types[1].Pictured; !slices.Equal(got, []string{"honda-civic", "toyota-corolla", "mazda-3"}) {
		t.Fatal(got)
	}
}
