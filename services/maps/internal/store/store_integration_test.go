package store_test

import (
	"context"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/maps/internal/store"
	"github.com/h2a26/go/services/maps/internal/zones"
	"github.com/h2a26/go/services/maps/migrations"
)

// TSD §11: the in-memory lookup agrees with PostGIS ST_Covers for random points.
func TestIndexAgreesWithPostGIS(t *testing.T) {
	pool := pgtest.Pool(t, migrations.FS)
	ctx := context.Background()
	st := store.Store{Pool: pool}
	if ok, err := st.SeedLocal(ctx, store.LocalCity{Regions: 6}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := st.SeedLocal(ctx, store.LocalCity{Regions: 6}); err != nil || ok {
		t.Fatal("seeded twice", err)
	}
	d, err := st.Load(ctx)
	if err != nil || len(d.Cities) != 1 || len(d.Zones) != 1 || len(d.Regions) == 0 || d.Version == "" {
		t.Fatalf("%+v %v", d, err)
	}
	ix := zones.New(d)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 400 {
		p := geo.Point{Lat: 2.55 + r.Float64()*1.2, Lng: 101.1 + r.Float64()*1.2}
		if i%4 == 0 { // around KLIA's edge
			p = geo.Offset(geo.Point{Lat: 2.7456, Lng: 101.7072}, r.Float64()*360, 3900+r.Float64()*200)
		}
		var inCity, inKLIA bool
		if err := pool.QueryRow(ctx, `SELECT
			public.ST_Covers((SELECT service_area FROM cities WHERE code = 'KUL'), public.ST_SetSRID(public.ST_MakePoint($2, $1), 4326)::public.geography),
			public.ST_Covers((SELECT geom FROM zones WHERE id = 'KUL-KLIA'), public.ST_SetSRID(public.ST_MakePoint($2, $1), 4326)::public.geography)`,
			p.Lat, p.Lng).Scan(&inCity, &inKLIA); err != nil {
			t.Fatal(err)
		}
		got := ix.Lookup(p)
		if got.InServiceArea != inCity || (len(got.Zones) == 1) != inKLIA {
			t.Fatalf("%v: index %+v, PostGIS city %v KLIA %v", p, got, inCity, inKLIA)
		}
		if got.InServiceArea && (got.Region < 0 || got.Region > 5) {
			t.Fatalf("%v: region %d", p, got.Region)
		}
	}
}

func TestImportTolls(t *testing.T) {
	pool := pgtest.Pool(t, migrations.FS)
	ctx := context.Background()
	st := store.Store{Pool: pool}
	n, err := st.ImportTolls(ctx, strings.NewReader("id,highway,osm_way_ids,system,lat,lng\nSGB,PLUS,1;2,CLOSED,3.06,101.71\nBTS,KESAS,3,OPEN\n"))
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, err := st.ImportTolls(ctx, strings.NewReader("A,X,5,OPEN\nB,Y,5,OPEN\n")); err == nil {
		t.Fatal("a way on two plazas must be refused")
	}
	ps, err := st.TollPlazas(ctx)
	if err != nil || len(ps) != 2 || ps[0].ID != "BTS" || !ps[1].Closed || len(ps[1].WayIDs) != 2 {
		t.Fatalf("%+v %v", ps, err)
	}
}
