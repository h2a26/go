package app

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// memStore is an in-memory Store with the database's uniqueness rules. A transaction
// works on a copy and replaces the state on success, so a failed use case leaves no trace.
type memStore struct {
	mu sync.Mutex
	st memState
}

type memState struct {
	trips   map[string]domain.Trip
	codes   map[string]string
	quotes  map[string]string
	riders  map[string]string // rider_active_trip
	drivers map[string]string // driver_active_assignment
	blocked map[string]bool
	idem    map[string][]byte
	events  []Event
}

func newMemStore() *memStore {
	return &memStore{st: memState{trips: map[string]domain.Trip{}, codes: map[string]string{}, quotes: map[string]string{},
		riders: map[string]string{}, drivers: map[string]string{}, blocked: map[string]bool{}, idem: map[string][]byte{}}}
}

func (s memState) clone() memState {
	c := s
	c.trips, c.codes, c.quotes = maps.Clone(s.trips), maps.Clone(s.codes), maps.Clone(s.quotes)
	c.riders, c.drivers, c.blocked, c.idem = maps.Clone(s.riders), maps.Clone(s.drivers), maps.Clone(s.blocked), maps.Clone(s.idem)
	c.events = append([]Event(nil), s.events...)
	return c
}

func (m *memStore) Tx(ctx context.Context, fn func(Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memTx{st: m.st.clone()}
	if err := fn(tx); err != nil {
		return err
	}
	m.st = tx.st
	return nil
}

func (m *memStore) Trip(_ context.Context, id string) (*domain.Trip, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.st.trips[id]
	if !ok {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	return &t, nil
}

func (m *memStore) ActiveAssignment(_ context.Context, driverID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st.drivers[driverID], nil
}

func (m *memStore) ActiveRiderTrip(_ context.Context, riderID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st.riders[riderID], nil
}

func (m *memStore) RiderTrips(_ context.Context, riderID, before string, limit int) ([]domain.PastTrip, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.PastTrip
	for _, t := range m.st.trips {
		if t.RiderID == riderID && t.State.Terminal() && (before == "" || t.ID < before) {
			out = append(out, domain.PastTrip{ID: t.ID, State: t.State, FinalFareSen: t.FinalFareSen})
		}
	}
	slices.SortFunc(out, func(a, b domain.PastTrip) int { return strings.Compare(b.ID, a.ID) })
	return out[:min(limit, len(out))], nil
}

func (m *memStore) Response(_ context.Context, scope, key string, _ []byte) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.st.idem[scope+"/"+key]
	return r, ok, nil
}

type memTx struct{ st memState }

func (t *memTx) LockTrip(_ context.Context, id string) (*domain.Trip, error) {
	tr, ok := t.st.trips[id]
	if !ok {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	tr.ReviewFlags = append([]string(nil), tr.ReviewFlags...)
	return &tr, nil
}

func (t *memTx) InsertTrip(_ context.Context, tr *domain.Trip) error {
	t.st.trips[tr.ID] = *tr
	return nil
}

func (t *memTx) UpdateTrip(_ context.Context, tr *domain.Trip) error {
	if t.st.trips[tr.ID].Version != tr.Version-1 {
		panic("version skipped")
	}
	t.st.trips[tr.ID] = *tr
	return nil
}

func (t *memTx) ClaimCode(_ context.Context, code, id string) (bool, error) {
	if _, ok := t.st.codes[code]; ok {
		return false, nil
	}
	t.st.codes[code] = id
	return true, nil
}

func (t *memTx) ClaimQuote(_ context.Context, q, id string) error {
	if _, ok := t.st.quotes[q]; ok {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonQuoteAlreadyClaimed, "")
	}
	t.st.quotes[q] = id
	return nil
}

func (t *memTx) RiderBlocked(_ context.Context, r string) (bool, error) { return t.st.blocked[r], nil }

func (t *memTx) ClaimRider(_ context.Context, r, id string) error {
	if _, ok := t.st.riders[r]; ok {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonActiveTripExists, "")
	}
	t.st.riders[r] = id
	return nil
}

func (t *memTx) ReleaseRider(_ context.Context, r, id string) error {
	if t.st.riders[r] == id {
		delete(t.st.riders, r)
	}
	return nil
}

func (t *memTx) ClaimDriver(_ context.Context, d, id string, _ time.Time) error {
	if _, ok := t.st.drivers[d]; ok {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonDriverAlreadyAssigned, "")
	}
	t.st.drivers[d] = id
	return nil
}

func (t *memTx) ReleaseDriver(_ context.Context, d, id string) error {
	if t.st.drivers[d] == id {
		delete(t.st.drivers, d)
	}
	return nil
}

func (t *memTx) Record(context.Context, string, int, string, string, time.Time) error { return nil }

func (t *memTx) Publish(_ context.Context, ev ...Event) error {
	t.st.events = append(t.st.events, ev...)
	return nil
}

func (t *memTx) Request(_ context.Context, scope, key string, _ []byte) ([]byte, bool, error) {
	r, ok := t.st.idem[scope+"/"+key]
	return r, ok, nil
}

func (t *memTx) Respond(_ context.Context, scope, key string, resp []byte) error {
	t.st.idem[scope+"/"+key] = resp
	return nil
}

func (m *memStore) PendingFares(_ context.Context, before time.Time, limit int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for id, t := range m.st.trips {
		if t.State == domain.CompletedPendingFare && t.CompletedAt.Before(before) && !t.Flagged(domain.FlagFareUnpriced) && len(ids) < limit {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (m *memStore) LostSearches(_ context.Context, before time.Time, limit int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for id, t := range m.st.trips {
		if t.State == domain.Searching && t.UpdatedAt.Before(before) && len(ids) < limit {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (t *memTx) SetRiderBlock(_ context.Context, r string, blockingSen int64) error {
	if blockingSen > 0 {
		t.st.blocked[r] = true
	} else {
		delete(t.st.blocked, r)
	}
	return nil
}

func (t *memTx) NotifyFare(context.Context, string) error { return nil }

func (t *memTx) RiderCancels(_ context.Context, r, reason string, since time.Time) (int, error) {
	n := 0
	for _, tr := range t.st.trips {
		if tr.RiderID == r && tr.State == domain.CancelledByRider && tr.CancelReason == reason && !tr.UpdatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}
