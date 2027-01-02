package app

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/maps/internal/photon"
)

// Kinds of a rider's own places.
const (
	KindHome   = "HOME"
	KindWork   = "WORK"
	KindCustom = "CUSTOM"
	KindRecent = "RECENT"
)

const (
	// placesTimeout is how long search waits for the index (TSD §5.7).
	placesTimeout = 400 * time.Millisecond
	maxPlaces     = 10 // results from the index
	maxOwn        = 5  // of the rider's own among the results
	maxCustom     = 10 // RID-FR-08
	maxRecent     = 20 // TSD §3
)

// ErrTooManyPlaces is a CUSTOM place past the limit.
var ErrTooManyPlaces = apperr.New(apperr.FailedPrecondition, "TOO_MANY_PLACES", "at most 10 places of your own")

// PlaceSearch is the PlacesProvider of TSD §5.7: Photon over our own index.
type PlaceSearch interface {
	Search(ctx context.Context, text string, near *geo.Point, lang string, limit int) ([]photon.Place, error)
	At(ctx context.Context, p geo.Point, lang string) (*photon.Place, error)
}

// RiderPlace is one of a rider's own places.
type RiderPlace struct {
	ID         uuid.UUID
	Kind       string
	Label      string
	PlaceID    string
	Name       string
	Address    string
	Category   string
	Point      geo.Point
	LastUsedAt time.Time
}

// Places keeps riders' own places. They are personal data and never logged (TSD §10).
type Places interface {
	RiderPlaces(ctx context.Context, rider uuid.UUID) ([]RiderPlace, error)
	SaveRiderPlace(ctx context.Context, rider uuid.UUID, p RiderPlace, maxCustom, maxRecent int) (RiderPlace, error)
	DeleteRiderPlace(ctx context.Context, rider, id uuid.UUID) error
}

// Autocomplete answers MapsService.Autocomplete: the rider's own places that match, then the
// index's. Either part may fail without the other.
func (s *Service) Autocomplete(ctx context.Context, req *mapsv1.AutocompleteRequest) (*mapsv1.AutocompleteResponse, error) {
	rider, err := riderID(req.GetRiderId())
	if err != nil {
		return nil, err
	}
	text := strings.Join(strings.Fields(req.GetText()), " ")
	if text == "" || utf8.RuneCountInString(text) > 100 {
		return nil, apperr.New(apperr.Invalid, "", "text must have 1 to 100 characters")
	}
	lang, err := language(req.GetLang())
	if err != nil {
		return nil, err
	}
	var near *geo.Point
	if req.GetNear() != nil {
		p, err := point(req.GetNear())
		if err != nil {
			return nil, err
		}
		near = &p
	}

	out := &mapsv1.AutocompleteResponse{}
	shown := map[string]bool{}
	own, err := s.Places.RiderPlaces(ctx, rider)
	if err != nil {
		slog.WarnContext(ctx, "search goes on without the rider's own places", obs.Err(err))
	}
	for _, p := range own {
		if len(out.Own) == maxOwn || !matches(p, text) || (p.PlaceID != "" && shown[p.PlaceID]) {
			continue
		}
		shown[p.PlaceID] = true
		out.Own = append(out.Own, p.proto(near))
	}

	found, answered := s.search(ctx, "search", func(ctx context.Context) ([]photon.Place, error) {
		return s.Search.Search(ctx, text, near, lang, maxPlaces)
	})
	if !answered {
		out.ProviderUnavailable = true
		return out, nil
	}
	for _, p := range found {
		if !shown[p.ID] {
			shown[p.ID] = true
			out.Places = append(out.Places, placeProto(p, near))
		}
	}
	if len(out.Own)+len(out.Places) == 0 {
		s.m.empty.Add(ctx, 1, metric.WithAttributes(attribute.String("lang", lang)))
	}
	return out, nil
}

// search calls the index with its deadline and counts how it went; false when it did not answer.
func (s *Service) search(ctx context.Context, endpoint string, call func(context.Context) ([]photon.Place, error)) ([]photon.Place, bool) {
	if s.Search == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, placesTimeout)
	defer cancel()
	start, result := time.Now(), "ok"
	ps, err := call(ctx)
	if err != nil {
		result = "error"
		slog.WarnContext(ctx, "place index did not answer", "endpoint", endpoint, obs.Err(err))
	}
	s.m.places.Record(ctx, time.Since(start).Seconds(),
		metric.WithAttributes(attribute.String("endpoint", endpoint), attribute.String("result", result)))
	return ps, err == nil
}

// ReverseGeocode answers MapsService.ReverseGeocode.
func (s *Service) ReverseGeocode(ctx context.Context, req *mapsv1.ReverseGeocodeRequest) (*mapsv1.ReverseGeocodeResponse, error) {
	p, err := point(req.GetPoint())
	if err != nil {
		return nil, err
	}
	lang, err := language(req.GetLang())
	if err != nil {
		return nil, err
	}
	found, answered := s.search(ctx, "reverse", func(ctx context.Context) ([]photon.Place, error) {
		at, err := s.Search.At(ctx, p, lang)
		if at == nil {
			return nil, err
		}
		return []photon.Place{*at}, err
	})
	if !answered {
		return nil, apperr.New(apperr.Unavailable, ReasonProviderUnavailable, "the place index did not answer")
	}
	out := &mapsv1.ReverseGeocodeResponse{}
	if len(found) > 0 {
		out.Place = placeProto(found[0], &p)
	}
	return out, nil
}

// ListPlaces answers MapsService.ListPlaces.
func (s *Service) ListPlaces(ctx context.Context, req *mapsv1.ListPlacesRequest) (*mapsv1.ListPlacesResponse, error) {
	rider, err := riderID(req.GetRiderId())
	if err != nil {
		return nil, err
	}
	ps, err := s.Places.RiderPlaces(ctx, rider)
	if err != nil {
		return nil, err
	}
	out := &mapsv1.ListPlacesResponse{}
	for _, p := range ps {
		if p.Kind == KindRecent {
			out.Recent = append(out.Recent, p.proto(nil))
		} else {
			out.Saved = append(out.Saved, p.proto(nil))
		}
	}
	return out, nil
}

// SavePlace answers MapsService.SavePlace.
func (s *Service) SavePlace(ctx context.Context, req *mapsv1.SavePlaceRequest) (*mapsv1.SavePlaceResponse, error) {
	rider, err := riderID(req.GetRiderId())
	if err != nil {
		return nil, err
	}
	in := req.GetPlace()
	pt, err := point(in.GetPoint())
	if err != nil {
		return nil, err
	}
	p := RiderPlace{ID: uuid.New(), Kind: req.GetKind(), PlaceID: in.GetPlaceId(), Name: strings.TrimSpace(in.GetName()),
		Address: strings.TrimSpace(in.GetAddress()), Category: in.GetCategory(), Point: pt, LastUsedAt: s.Clock.Now()}
	switch p.Kind {
	case KindHome, KindWork, KindRecent:
	case KindCustom:
		p.Label = strings.TrimSpace(req.GetLabel())
		if n := utf8.RuneCountInString(p.Label); n == 0 || n > 40 {
			return nil, apperr.New(apperr.Invalid, "", "a label of 1 to 40 characters is required")
		}
	default:
		return nil, apperr.New(apperr.Invalid, "", "kind must be HOME, WORK, CUSTOM or RECENT")
	}
	if n := utf8.RuneCountInString(p.Name); n == 0 || n > 200 || utf8.RuneCountInString(p.Address) > 300 ||
		len(p.PlaceID) > 100 || len(p.Category) > 20 {
		return nil, apperr.New(apperr.Invalid, "", "the place needs a name, and its texts are limited in length")
	}
	if p.Category == "" {
		p.Category = "OTHER"
	}
	saved, err := s.Places.SaveRiderPlace(ctx, rider, p, maxCustom, maxRecent)
	if err != nil {
		return nil, err
	}
	return &mapsv1.SavePlaceResponse{Place: saved.proto(nil)}, nil
}

// DeletePlace answers MapsService.DeletePlace.
func (s *Service) DeletePlace(ctx context.Context, req *mapsv1.DeletePlaceRequest) (*mapsv1.DeletePlaceResponse, error) {
	rider, err := riderID(req.GetRiderId())
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetId())
	if err != nil {
		return nil, apperr.New(apperr.Invalid, "", "id must be a UUID")
	}
	return &mapsv1.DeletePlaceResponse{}, s.Places.DeleteRiderPlace(ctx, rider, id)
}

func riderID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return id, apperr.New(apperr.Invalid, "", "rider_id must be a UUID")
	}
	return id, nil
}

func language(l string) (string, error) {
	switch l {
	case "":
		return "en", nil
	case "en", "ms", "zh":
		return l, nil
	}
	return "", apperr.New(apperr.Invalid, "", "lang must be en, ms or zh")
}

// matches reports whether every word of text begins a word of the place. Chinese is written
// without spaces, so there a word may also begin inside.
func matches(p RiderPlace, text string) bool {
	kind := ""
	if p.Kind == KindHome || p.Kind == KindWork {
		kind = p.Kind
	}
	hay := " " + words(p.Label+" "+p.Name+" "+p.Address+" "+kind)
	for w := range strings.FieldsSeq(words(text)) {
		if r, _ := utf8.DecodeRuneInString(w); !unicode.Is(unicode.Han, r) {
			w = " " + w
		}
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// words is s in lower case with everything but letters and digits as single spaces.
func words(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}), " ")
}

func (p RiderPlace) proto(near *geo.Point) *mapsv1.RiderPlace {
	return &mapsv1.RiderPlace{Id: p.ID.String(), Kind: p.Kind, Label: p.Label, LastUsedAtMs: p.LastUsedAt.UnixMilli(),
		Place: placeProto(photon.Place{ID: p.PlaceID, Name: p.Name, Address: p.Address, Point: p.Point, Category: p.Category}, near)}
}

func placeProto(p photon.Place, near *geo.Point) *mapsv1.Place {
	out := &mapsv1.Place{PlaceId: p.ID, Name: p.Name, Address: p.Address, Category: p.Category, Street: p.Street, Area: p.Area,
		Point: &commonv1.LatLng{LatE7: geo.E7(p.Point.Lat), LngE7: geo.E7(p.Point.Lng)}}
	if near != nil {
		out.DistanceM = int32(math.Round(geo.Distance(*near, p.Point)))
	}
	return out
}
