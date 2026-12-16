// Package geostore is pricing's valkey-geo adapter (pricing TSD §3): signed quotes,
// demand counters, surge maps, and the supply samples location writes.
package geostore

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"

	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

var (
	//go:embed count_once.lua
	countOnceSrc string
	countOnce    = valkey.NewLuaScript(countOnceSrc)
	//go:embed surge_write.lua
	surgeWriteSrc string
	surgeWrite    = valkey.NewLuaScript(surgeWriteSrc)
)

// DemandTTL keeps demand counters for the longest surge window with room to spare.
const DemandTTL = 30 * time.Minute

// Store implements the app's Valkey ports.
type Store struct{ Client valkey.Client }

var (
	_ app.Quotes = Store{}
	_ app.Surges = Store{}
)

// Keys (TSD §3). A res-7 cell's supply, demand and rider keys share its slot, so the
// surge job's per-cell reads and the counting script stay on one shard.
func quoteKey(id string) string { return "q:{" + id + "}" }
func minute(t time.Time) string { return strconv.FormatInt(t.Unix()/60, 10) }
func demKey(cell string, at time.Time) string {
	return "dem7:{" + cell + "}:" + minute(at)
}
func ridersKey(cell string, at time.Time) string { return "dem7h:{" + cell + "}:" + minute(at) }
func seenKey(cell, eventID string) string        { return "dem7:{" + cell + "}:seen:" + eventID }
func tripCellKey(tripID string) string           { return "prq:{" + tripID + "}" }

// SupplyKey is location's sup7:{cell}:{minute} (location geostore.SupplyKey).
func SupplyKey(cell string, at time.Time) string { return "sup7:{" + cell + "}:" + minute(at) }
func surgeKey(city, tier string) string          { return "surge:" + city + ":" + tier }
func emergencyKey(city string) string            { return "ecap:" + city }

// PutQuotes implements app.Quotes.
func (s Store) PutQuotes(ctx context.Context, signed map[string][]byte, ttl time.Duration) error {
	b := s.Client.B()
	cmds := make(valkey.Commands, 0, len(signed))
	for id, v := range signed {
		cmds = append(cmds, b.Set().Key(quoteKey(id)).Value(valkey.BinaryString(v)).PxMilliseconds(ttl.Milliseconds()).Build())
	}
	return first(s.Client.DoMulti(ctx, cmds...))
}

// Quote implements app.Quotes.
func (s Store) Quote(ctx context.Context, id string) ([]byte, bool, error) {
	v, err := s.Client.Do(ctx, s.Client.B().Get().Key(quoteKey(id)).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, false, nil
	}
	return v, err == nil, err
}

// CountQuoting implements app.Quotes: PFCOUNT over the window's keys counts each rider
// once however often they quote, so no session dedupe key is needed.
func (s Store) CountQuoting(ctx context.Context, cell, riderID string, at time.Time) error {
	b := s.Client.B()
	k := ridersKey(cell, at)
	return first(s.Client.DoMulti(ctx, b.Pfadd().Key(k).Element(riderID).Build(),
		b.Pexpire().Key(k).Milliseconds(DemandTTL.Milliseconds()).Build()))
}

// CountBooking implements app.Quotes.
func (s Store) CountBooking(ctx context.Context, eventID, tripID, cell, tier string, at time.Time) error {
	b := s.Client.B()
	if err := s.Client.Do(ctx, b.Set().Key(tripCellKey(tripID)).Value(cell+"|"+tier).
		PxMilliseconds(DemandTTL.Milliseconds()).Build()).Error(); err != nil {
		return err
	}
	return countOnce.Exec(ctx, s.Client, []string{seenKey(cell, eventID), demKey(cell, at)},
		[]string{"book:" + tier, strconv.FormatInt(DemandTTL.Milliseconds(), 10)}).Error()
}

// CountNoDriver implements app.Quotes.
func (s Store) CountNoDriver(ctx context.Context, eventID, tripID string, at time.Time) (bool, error) {
	v, err := s.Client.Do(ctx, s.Client.B().Get().Key(tripCellKey(tripID)).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	cell, tier, ok := strings.Cut(v, "|")
	if !ok {
		return false, nil
	}
	return true, countOnce.Exec(ctx, s.Client, []string{seenKey(cell, eventID), demKey(cell, at)},
		[]string{"nodrv:" + tier, strconv.FormatInt(DemandTTL.Milliseconds(), 10)}).Error()
}

// ReadWindow implements app.Surges: per cell, HGETALL of each minute's supply sample
// and demand counters and one PFCOUNT over the minutes, pipelined in chunks.
func (s Store) ReadWindow(ctx context.Context, cells []string, minutes []time.Time) (app.Window, error) {
	w := app.Window{Supply: map[string]map[int64]map[string]int{}, Bookings: map[string]map[string]int{},
		NoDriver: map[string]map[string]int{}, Riders: map[string]int{}}
	b := s.Client.B()
	const perChunk = 200 // cells
	for lo := 0; lo < len(cells); lo += perChunk {
		chunk := cells[lo:min(lo+perChunk, len(cells))]
		var cmds valkey.Commands
		for _, c := range chunk {
			riders := make([]string, len(minutes))
			for i, m := range minutes {
				cmds = append(cmds, b.Hgetall().Key(SupplyKey(c, m)).Build(), b.Hgetall().Key(demKey(c, m)).Build())
				riders[i] = ridersKey(c, m)
			}
			cmds = append(cmds, b.Pfcount().Key(riders...).Build())
		}
		res := s.Client.DoMulti(ctx, cmds...)
		i := 0
		for _, c := range chunk {
			for _, m := range minutes {
				sup, err := res[i].AsIntMap()
				if err != nil {
					return app.Window{}, fmt.Errorf("geostore: supply: %w", err)
				}
				if len(sup) > 0 {
					if w.Supply[c] == nil {
						w.Supply[c] = map[int64]map[string]int{}
					}
					byTier := map[string]int{}
					for t, n := range sup {
						byTier[t] = int(n)
					}
					w.Supply[c][m.Unix()/60] = byTier
				}
				dem, err := res[i+1].AsIntMap()
				if err != nil {
					return app.Window{}, fmt.Errorf("geostore: demand: %w", err)
				}
				for f, n := range dem {
					kind, tier, _ := strings.Cut(f, ":")
					var into map[string]map[string]int
					switch kind {
					case "book":
						into = w.Bookings
					case "nodrv":
						into = w.NoDriver
					default:
						continue
					}
					if into[c] == nil {
						into[c] = map[string]int{}
					}
					into[c][tier] += int(n)
				}
				i += 2
			}
			n, err := res[i].AsInt64()
			if err != nil {
				return app.Window{}, fmt.Errorf("geostore: riders: %w", err)
			}
			if n > 0 {
				w.Riders[c] = int(n)
			}
			i++
		}
	}
	return w, nil
}

// SurgeMap implements app.Surges.
func (s Store) SurgeMap(ctx context.Context, city, tier string) (app.SurgeMap, error) {
	h, err := s.Client.Do(ctx, s.Client.B().Hgetall().Key(surgeKey(city, tier)).Build()).AsStrMap()
	if err != nil {
		return app.SurgeMap{}, err
	}
	m := app.SurgeMap{Version: h["_ver"], Cells: map[string]int{}}
	if ms, err := strconv.ParseInt(h["_at"], 10, 64); err == nil {
		m.At = time.UnixMilli(ms).UTC()
	}
	for f, v := range h {
		if strings.HasPrefix(f, "_") {
			continue
		}
		if x, err := strconv.Atoi(v); err == nil {
			m.Cells[f] = x
		}
	}
	return m, nil
}

// SurgeVersion implements app.Surges.
func (s Store) SurgeVersion(ctx context.Context, city, tier string) (string, error) {
	v, err := s.Client.Do(ctx, s.Client.B().Hget().Key(surgeKey(city, tier)).Field("_ver").Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return "", nil
	}
	return v, err
}

// WriteSurge implements app.Surges: the whole map replaced atomically, no TTL.
func (s Store) WriteSurge(ctx context.Context, city, tier string, m app.SurgeMap) error {
	args := []string{"_ver", m.Version, "_at", strconv.FormatInt(m.At.UnixMilli(), 10)}
	for c, x := range m.Cells {
		args = append(args, c, strconv.Itoa(x))
	}
	return surgeWrite.Exec(ctx, s.Client, []string{surgeKey(city, tier)}, args).Error()
}

// EmergencyCap implements app.Surges. SetEmergencyCap (ops-bff, not built) will write
// ecap:{city}; until then `SET ecap:KUL 1` switches it on locally.
func (s Store) EmergencyCap(ctx context.Context, city string) (bool, error) {
	v, err := s.Client.Do(ctx, s.Client.B().Get().Key(emergencyKey(city)).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return v == "1", err
}

func first(rs []valkey.ValkeyResult) error {
	for _, r := range rs {
		if err := r.Error(); err != nil {
			return err
		}
	}
	return nil
}

func voucherKey(riderID string) string { return "vch:{" + riderID + "}" }

// Vouchers implements app.VoucherCache.
func (s Store) Vouchers(ctx context.Context, riderID string) ([]domain.Voucher, error) {
	v, err := s.Client.Do(ctx, s.Client.B().Get().Key(voucherKey(riderID)).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l pricingv1.ListVouchersResponse
	if err := proto.Unmarshal(v, &l); err != nil {
		return nil, err
	}
	out := make([]domain.Voucher, 0, len(l.GetVouchers()))
	for _, x := range l.GetVouchers() {
		out = append(out, domain.Voucher{ID: x.GetVoucherId(), RefundID: x.GetRefundId(), RiderID: riderID,
			Amount: x.GetAmountMinor(), State: x.GetState(), ExpiresAt: time.UnixMilli(x.GetExpiresAtMs()).UTC()})
	}
	return out, nil
}

// PutVouchers implements app.VoucherCache: no TTL, deleted when the rider has none.
func (s Store) PutVouchers(ctx context.Context, riderID string, vs []domain.Voucher) error {
	if len(vs) == 0 {
		return s.Client.Do(ctx, s.Client.B().Del().Key(voucherKey(riderID)).Build()).Error()
	}
	l := &pricingv1.ListVouchersResponse{}
	for _, v := range vs {
		l.Vouchers = append(l.Vouchers, &pricingv1.Voucher{VoucherId: v.ID, RefundId: v.RefundID, AmountMinor: v.Amount,
			State: v.State, ExpiresAtMs: v.ExpiresAt.UnixMilli()})
	}
	b, err := proto.Marshal(l)
	if err != nil {
		return err
	}
	return s.Client.Do(ctx, s.Client.B().Set().Key(voucherKey(riderID)).Value(valkey.BinaryString(b)).Build()).Error()
}

func carryKey(riderID string) string { return "carry:{" + riderID + "}" }

// readCarry is carry:{rider}: the items and the event time behind them.
func (s Store) readCarry(ctx context.Context, riderID string) (*paymentsv1.RiderOutstandingChanged, error) {
	v, err := s.Client.Do(ctx, s.Client.B().Get().Key(carryKey(riderID)).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m paymentsv1.RiderOutstandingChanged
	if err := proto.Unmarshal(v, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// Carried implements app.CarryCache.
func (s Store) Carried(ctx context.Context, riderID string) ([]domain.Carried, error) {
	m, err := s.readCarry(ctx, riderID)
	if err != nil || m == nil {
		return nil, err
	}
	out := make([]domain.Carried, 0, len(m.GetItems()))
	for _, it := range m.GetItems() {
		out = append(out, domain.Carried{FromTripID: it.GetTripId(), Kind: it.GetKind(), Amount: it.GetAmountMinor()})
	}
	return out, nil
}

// PutCarried implements app.CarryCache. One consumer partition serves a rider, so the read
// and the write are not raced by another writer for the same key. With no items the key
// stays as a marker of the event time, so a late older event cannot bring items back.
func (s Store) PutCarried(ctx context.Context, riderID string, items []domain.Carried, at time.Time) error {
	m, err := s.readCarry(ctx, riderID)
	if err != nil {
		return err
	}
	if m != nil && m.GetAtMs() > at.UnixMilli() {
		return nil
	}
	n := &paymentsv1.RiderOutstandingChanged{RiderId: riderID, AtMs: at.UnixMilli()}
	for _, it := range items {
		n.Items = append(n.Items, &paymentsv1.OutstandingEntry{TripId: it.FromTripID, Kind: it.Kind, AmountMinor: it.Amount})
	}
	b, err := proto.Marshal(n)
	if err != nil {
		return err
	}
	return s.Client.Do(ctx, s.Client.B().Set().Key(carryKey(riderID)).Value(valkey.BinaryString(b)).Build()).Error()
}
