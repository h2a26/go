// Package photon is the client of our Photon place index (ADR-0022 D3): search as you type
// and reverse geocoding. What riders search for and where they stand is personal data, and
// Photon takes both in the URL, so errors from here never carry the URL.
package photon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/h2a26/go/internal/geo"
)

// Client talks to one Photon pool.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

// NewClient returns a client with keep-alive connections.
func NewClient(baseURL string, maxConns int) *Client {
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), HTTP: &http.Client{Transport: &http.Transport{
		DialContext:  (&net.Dialer{Timeout: time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns: maxConns, MaxIdleConnsPerHost: maxConns, MaxConnsPerHost: maxConns, IdleConnTimeout: 90 * time.Second,
	}}}
}

// Place is one result.
type Place struct {
	ID       string // osm:way:123
	Name     string
	Address  string // street, area, city and state, without the name
	Street   string // empty when the place is the street
	Area     string // the part of town people know it by, such as "Brickfields", or the town
	Point    geo.Point
	Category string
}

// sameSpot is how close two results with one name are to be one place to a rider: a station is
// a building, platforms, a taxi rank and bus stops in OSM.
const sameSpot = 300 // metres

// Search finds places for text, those near the point first when there is one, and gives each
// place once. The ranking (zoom, scale) did best of eight pairs in searchbench.
func (c *Client) Search(ctx context.Context, text string, near *geo.Point, lang string, limit int) ([]Place, error) {
	q := url.Values{"q": {text}, "lang": {lang}, "limit": {strconv.Itoa(2 * limit)},
		"osm_tag": {"!amenity:atm", "!amenity:parking_space"}}
	if near != nil {
		setPoint(q, *near)
		q.Set("zoom", "12")
		q.Set("location_bias_scale", "0.4")
	}
	found, err := c.get(ctx, "/api", q)
	if err != nil {
		return nil, err
	}
	out := make([]Place, 0, limit)
	for _, f := range found {
		p, ok := f.place()
		if ok && len(out) < limit && !slices.ContainsFunc(out, func(o Place) bool {
			return strings.EqualFold(o.Name, p.Name) && geo.Distance(o.Point, p.Point) < sameSpot
		}) {
			out = append(out, p)
		}
	}
	return out, nil
}

// At returns what is nearest to p within 200 m, if anything, with the part of town p is in.
func (c *Client) At(ctx context.Context, p geo.Point, lang string) (*Place, error) {
	var area string
	var wg sync.WaitGroup
	wg.Go(func() { area = c.areaAt(ctx, p, lang) })
	q := url.Values{"lang": {lang}, "limit": {"1"}, "radius": {"0.2"}}
	setPoint(q, p)
	fs, err := c.get(ctx, "/reverse", q)
	wg.Wait()
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		// Photon's own district is one it ranks high, not one that is near: for Masjid Negara it says
		// Bukit Bintang, 2 km away, and not Brickfields.
		f.Properties.District = area
		if v, ok := f.place(); ok {
			return &v, nil
		}
	}
	return nil, nil
}

// areaRadius is how far the middle of a suburb may be: suburbs are 2 to 3 km apart in Kuala Lumpur, and
// farther than this it may be over a river or a border.
const areaRadius = 1.6 // km

// shortForm is the name that people use, where OpenStreetMap has it in brackets.
var shortForm = regexp.MustCompile(`\(([A-Z]{2,6})\)$`)

// areaAt is the nearest suburb or quarter; empty when there is none, or no answer: the town is still known.
func (c *Client) areaAt(ctx context.Context, p geo.Point, lang string) string {
	q := url.Values{"lang": {lang}, "limit": {"1"}, "radius": {strconv.FormatFloat(areaRadius, 'f', -1, 64)}, "osm_tag": {"place:suburb", "place:quarter"}}
	setPoint(q, p)
	fs, err := c.get(ctx, "/reverse", q)
	if err != nil || len(fs) == 0 {
		return ""
	}
	g := fs[0].Geometry.Coordinates
	if len(g) != 2 || geo.Distance(p, geo.Point{Lat: g[1], Lng: g[0]}) > areaRadius*1000 {
		return ""
	}
	name := fs[0].Properties.Name
	if m := shortForm.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return name
}

func setPoint(q url.Values, p geo.Point) {
	q.Set("lat", strconv.FormatFloat(p.Lat, 'f', 6, 64))
	q.Set("lon", strconv.FormatFloat(p.Lng, 'f', 6, 64))
}

type feature struct {
	Properties struct {
		OsmType     string `json:"osm_type"`
		OsmID       int64  `json:"osm_id"`
		Key         string `json:"osm_key"`
		Value       string `json:"osm_value"`
		Name        string `json:"name"`
		HouseNumber string `json:"housenumber"`
		Street      string `json:"street"`
		Locality    string `json:"locality"`
		District    string `json:"district"`
		City        string `json:"city"`
		County      string `json:"county"`
		State       string `json:"state"`
	} `json:"properties"`
	Geometry struct {
		Coordinates []float64 `json:"coordinates"`
	} `json:"geometry"`
}

func (c *Client) get(ctx context.Context, path string, q url.Values) ([]feature, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, errors.New("photon: bad base URL")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the URL
		}
		return nil, fmt.Errorf("photon %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) // the message may repeat the query
		return nil, fmt.Errorf("photon %s: http %d", path, resp.StatusCode)
	}
	var fc struct {
		Features []feature `json:"features"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&fc); err != nil {
		return nil, fmt.Errorf("photon %s: unreadable answer", path)
	}
	return fc.Features, nil
}

func (f feature) place() (Place, bool) {
	p, g := f.Properties, f.Geometry.Coordinates
	kind := map[string]string{"N": "node", "W": "way", "R": "relation"}[p.OsmType]
	if kind == "" || len(g) != 2 {
		return Place{}, false
	}
	road := strings.TrimSpace(p.HouseNumber + " " + p.Street)
	if p.Street == "" {
		road = ""
	}
	name, _, _ := strings.Cut(p.Name, ";") // OSM's way to give several names
	name = strings.TrimSpace(name)
	if name == "" {
		name = road
	}
	if name == "" {
		return Place{}, false
	}
	city := p.City
	if city == "" {
		city = p.County
	}
	var parts []string
	for _, s := range []string{road, p.Locality, p.District, city, p.State} {
		if s != "" && s != name && !contains(parts, s) {
			parts = append(parts, s)
		}
	}
	street, area := p.Street, ""
	if name == p.Street || name == road {
		street = ""
	}
	for _, s := range []string{p.District, city} {
		if area == "" && s != name {
			area = s
		}
	}
	return Place{ID: fmt.Sprintf("osm:%s:%d", kind, p.OsmID), Name: name, Address: strings.Join(parts, ", "), Street: street, Area: area,
		Point: geo.Point{Lat: g[1], Lng: g[0]}, Category: category(p.Key, p.Value)}, true
}

func contains(parts []string, s string) bool {
	for _, p := range parts {
		if strings.EqualFold(p, s) {
			return true
		}
	}
	return false
}

// category groups OSM's tags for the app's icons.
func category(key, value string) string {
	switch key {
	case "aeroway":
		return "AIRPORT"
	case "railway", "public_transport":
		return "STATION"
	case "shop":
		return "SHOPPING"
	case "highway":
		if value == "bus_stop" {
			return "STATION"
		}
		return "STREET"
	case "place", "boundary":
		if value == "house" {
			return "HOME"
		}
		return "AREA"
	}
	switch value {
	case "restaurant", "cafe", "fast_food", "food_court", "bar", "pub":
		return "FOOD"
	case "hotel", "hostel", "guest_house", "motel", "apartment":
		return "HOTEL"
	case "hospital", "clinic", "doctors", "pharmacy", "dentist":
		return "HEALTH"
	case "school", "university", "college", "kindergarten", "library":
		return "EDUCATION"
	case "place_of_worship", "mosque", "church", "temple":
		return "WORSHIP"
	case "bus_station", "ferry_terminal":
		return "STATION"
	case "marketplace", "retail", "mall":
		return "SHOPPING"
	case "residential", "apartments", "house":
		return "HOME"
	}
	return "OTHER"
}
