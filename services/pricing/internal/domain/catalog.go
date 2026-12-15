package domain

import (
	"fmt"
	"slices"

	"github.com/h2a26/go/internal/carpics"
	"github.com/h2a26/go/internal/svctypes"
)

// Service type catalog (SVC FSD, ADR-0020): what the apps show for each type a city
// offers. Fares stay in Params; a type is offered when the city quotes it (City.Tiers)
// and the catalog describes it.

// Text is a string per language (en, ms, zh); English is required.
type Text map[string]string

// In returns the text in lang, else English.
func (t Text) In(lang string) string {
	if s, ok := t[lang]; ok && s != "" {
		return s
	}
	return t["en"]
}

// TypeDisplay is one service type as the apps show it.
type TypeDisplay struct {
	ID    string
	Names Text
	// Family is ignored: families come from the service type registry (ADR-0020 r2).
	// Kept so catalog versions stored before revision 2 still read and patch.
	Family   string `json:",omitempty"`
	Promise  Text
	Seats    int
	Lead     string   // picture key drawn in the ride list
	Pictured []string // picture keys for the about sheet (SVC FSD §2.1)
	// PicturedNames are the models' names in the order of Pictured.
	PicturedNames []string
}

// CityCatalog is one city's list, in the order the rider sees it.
type CityCatalog struct {
	Default string
	Types   []TypeDisplay
}

// Catalog is the set pricing.catalog (ADR-0018, four-eyes).
type Catalog struct {
	Cities  map[string]CityCatalog
	Version string `json:"-"`
}

// DefaultCatalog is the launch catalog (SVC FSD §2).
func DefaultCatalog() Catalog {
	return Catalog{Cities: map[string]CityCatalog{"KUL": {Default: "car", Types: []TypeDisplay{
		{ID: "car", Names: Text{"en": "Just Go", "ms": "Just Go", "zh": "Just Go"},
			Promise: Text{"en": "The nearest good car at a fair price", "ms": "Kereta terdekat pada harga berpatutan", "zh": "附近的好车，公道的价格"},
			Seats:   4, Lead: "perodua-bezza", Pictured: []string{"perodua-bezza", "perodua-myvi", "proton-saga"},
			PicturedNames: []string{"Perodua Bezza", "Perodua Myvi", "Proton Saga"}},
		{ID: "car_plus", Names: Text{"en": "Standard | Plus", "ms": "Standard | Plus", "zh": "Standard | Plus"},
			Promise: Text{"en": "Newer, roomier cars and top-rated drivers", "ms": "Kereta lebih baharu dan luas, pemandu berpenarafan tinggi", "zh": "更新更宽敞的车，高评分司机"},
			Seats:   4, Lead: "honda-civic", Pictured: []string{"honda-civic", "toyota-corolla", "mazda-3"},
			PicturedNames: []string{"Honda Civic", "Toyota Corolla", "Mazda 3"}},
		{ID: "car_xl", Names: Text{"en": "Standard | 6 Seats", "ms": "Standard | 6 Tempat Duduk", "zh": "Standard | 6座"},
			Promise: Text{"en": "Room for six, or four with luggage", "ms": "Muat enam orang, atau empat dengan bagasi", "zh": "可坐六人，或四人加行李"},
			Seats:   6, Lead: "perodua-alza", Pictured: []string{"perodua-alza", "toyota-veloz", "mitsubishi-xpander"},
			PicturedNames: []string{"Perodua Alza", "Toyota Veloz", "Mitsubishi Xpander"}},
	}}}}
}

// CheckTypes refuses a proposal that offers a type the registry does not have active. It
// runs on proposals only, so a stored catalog never stops pricing from starting; Offered
// drops a type retired since.
func (c Catalog) CheckTypes(reg svctypes.Registry) error {
	for code, cc := range c.Cities {
		for _, t := range cc.Types {
			if !reg.Active(t.ID) {
				return fmt.Errorf("%s: %q is not an active service type in the registry", code, t.ID)
			}
		}
	}
	return nil
}

// Validate refuses a type the city has no fare table for, a picture key without pictures,
// and a default that is not on the list. fares are the current pricing parameters.
func (c Catalog) Validate(fares Params) error {
	if len(c.Cities) == 0 {
		return fmt.Errorf("no cities")
	}
	for code, cc := range c.Cities {
		if len(cc.Types) == 0 {
			return fmt.Errorf("%s: no service types", code)
		}
		var ids []string
		for _, t := range cc.Types {
			switch {
			case slices.Contains(ids, t.ID):
				return fmt.Errorf("%s: %s listed twice", code, t.ID)
			case t.Names["en"] == "" || t.Promise["en"] == "":
				return fmt.Errorf("%s/%s: an English name and promise are required", code, t.ID)
			case t.Seats <= 0:
				return fmt.Errorf("%s/%s: Seats must be positive", code, t.ID)
			case !carpics.Known(t.Lead) || !slices.Contains(t.Pictured, t.Lead):
				return fmt.Errorf("%s/%s: Lead must be a known picture key in Pictured", code, t.ID)
			case len(t.PicturedNames) != len(t.Pictured):
				return fmt.Errorf("%s/%s: one name per pictured model", code, t.ID)
			}
			if _, ok := fares.Rule(code, t.ID); !ok {
				return fmt.Errorf("%s/%s: no fare table", code, t.ID)
			}
			for _, k := range t.Pictured {
				if !carpics.Known(k) {
					return fmt.Errorf("%s/%s: no pictures for %q", code, t.ID, k)
				}
			}
			ids = append(ids, t.ID)
		}
		if !slices.Contains(ids, cc.Default) {
			return fmt.Errorf("%s: default %q is not on the list", code, cc.Default)
		}
	}
	return nil
}

// Offered is a city's types in catalog order that the city also quotes and the registry
// has active (a type retired after the catalog was approved is dropped, not an error).
func (c Catalog) Offered(code string, city City, reg svctypes.Registry) (CityCatalog, bool) {
	cc, ok := c.Cities[code]
	if !ok {
		return CityCatalog{}, false
	}
	out := CityCatalog{Default: cc.Default}
	for _, t := range cc.Types {
		if slices.Contains(city.Tiers, t.ID) && reg.Active(t.ID) {
			t.Family = reg.Family(t.ID)
			out.Types = append(out.Types, t)
		}
	}
	if len(out.Types) == 0 {
		return CityCatalog{}, false
	}
	if !slices.ContainsFunc(out.Types, func(t TypeDisplay) bool { return t.ID == cc.Default }) {
		out.Default = out.Types[0].ID
	}
	return out, true
}
