package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/maps/internal/app"
	"github.com/h2a26/go/services/maps/internal/store"
	"github.com/h2a26/go/services/maps/migrations"
)

func TestRiderPlaces(t *testing.T) {
	st, ctx := store.Store{Pool: pgtest.Pool(t, migrations.FS)}, context.Background()
	me, other := uuid.New(), uuid.New()
	at := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	kl := geo.Point{Lat: 3.139, Lng: 101.6869}
	save := func(rider uuid.UUID, kind, label, placeID, name string, p geo.Point) (app.RiderPlace, error) {
		at = at.Add(time.Minute)
		return st.SaveRiderPlace(ctx, rider, app.RiderPlace{ID: uuid.New(), Kind: kind, Label: label, PlaceID: placeID, Name: name,
			Category: "OTHER", Point: p, LastUsedAt: at}, 2, 3)
	}
	must := func(p app.RiderPlace, err error) app.RiderPlace {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	names := func(rider uuid.UUID) (out []string) {
		t.Helper()
		ps, err := st.RiderPlaces(ctx, rider)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			out = append(out, p.Kind+":"+p.Name)
		}
		return out
	}
	must(save(me, app.KindRecent, "", "", "Pin", kl))
	must(save(me, app.KindWork, "", "osm:way:1", "Old office", kl))
	must(save(me, app.KindWork, "", "osm:way:2", "Office", kl))
	must(save(me, app.KindCustom, "Mak", "", "Mak's", kl))
	must(save(me, app.KindCustom, "Gym", "", "Old gym", kl))
	gym := must(save(me, app.KindCustom, "gym", "", "Gym", kl)) // the same label: replaced, not a third
	if _, err := save(me, app.KindCustom, "Third", "", "Third", kl); !errors.Is(err, app.ErrTooManyPlaces) {
		t.Fatalf("past the limit: %v", err)
	}
	must(save(me, app.KindRecent, "", "", "Same pin", geo.Offset(kl, 90, 10)))
	must(save(me, app.KindRecent, "", "osm:way:3", "Mall", kl))
	must(save(me, app.KindHome, "", "", "Home", kl))
	must(save(other, app.KindHome, "", "", "Other home", kl))
	want := "[HOME:Home WORK:Office CUSTOM:Gym CUSTOM:Mak's RECENT:Mall RECENT:Same pin]"
	if got := fmt.Sprint(names(me)); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	if d := geo.Distance(gym.Point, kl); d > 0.1 || gym.LastUsedAt.IsZero() {
		t.Errorf("%+v", gym)
	}
	for i := range 4 {
		must(save(me, app.KindRecent, "", fmt.Sprintf("osm:node:%d", i), fmt.Sprint(i), kl))
	}
	if got := fmt.Sprint(names(me)[4:]); got != "[RECENT:3 RECENT:2 RECENT:1]" {
		t.Errorf("only the latest three stay: %s", got)
	}
	if err := st.DeleteRiderPlace(ctx, other, gym.ID); err != nil || len(names(me)) != 7 {
		t.Fatal("another rider deleted it", err)
	}
	if err := st.DeleteRiderPlace(ctx, me, gym.ID); err != nil || len(names(me)) != 6 {
		t.Fatal("not deleted", err)
	}
}
