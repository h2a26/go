// Package store reads and writes maps' Postgres schema (maps TSD §3): the zone index's
// data, toll plazas, and the local seed.
package store

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/mapmatch"
	"github.com/h2a26/go/services/maps/internal/zones"
)

// Store is the maps schema.
type Store struct{ Pool *pgxpool.Pool }

// Load reads every city, active zone and dispatch-region cell.
func (s Store) Load(ctx context.Context) (zones.Data, error) {
	var d zones.Data
	h := fnv.New64a()
	rows, err := s.Pool.Query(ctx, `SELECT code, name, tz, speed_factor_kmh, public.ST_AsGeoJSON(service_area) FROM cities ORDER BY code`)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var c zones.City
		var gj string
		if err := rows.Scan(&c.Code, &c.Name, &c.TZ, &c.SpeedKmh, &gj); err != nil {
			rows.Close()
			return d, err
		}
		if c.Area, err = zones.ParseGeoJSON([]byte(gj)); err != nil {
			rows.Close()
			return d, fmt.Errorf("city %s: %w", c.Code, err)
		}
		fmt.Fprintf(h, "c%s%g%s;", c.Code, c.SpeedKmh, gj)
		d.Cities = append(d.Cities, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, err
	}
	rows, err = s.Pool.Query(ctx, `SELECT id, city, kind, version, public.ST_AsGeoJSON(geom) FROM zones
		WHERE state = 'ACTIVE' AND valid_from <= now() AND (valid_to IS NULL OR valid_to > now()) ORDER BY id`)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var z zones.Zone
		var v int
		var gj string
		if err := rows.Scan(&z.ID, &z.City, &z.Kind, &v, &gj); err != nil {
			rows.Close()
			return d, err
		}
		if z.Geom, err = zones.ParseGeoJSON([]byte(gj)); err != nil {
			rows.Close()
			return d, fmt.Errorf("zone %s: %w", z.ID, err)
		}
		fmt.Fprintf(h, "z%s@%d;", z.ID, v)
		d.Zones = append(d.Zones, z)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, err
	}
	d.Regions = map[string]int{}
	rows, err = s.Pool.Query(ctx, `SELECT cell5, region FROM dispatch_region_cells ORDER BY cell5`)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var cell string
		var reg int
		if err := rows.Scan(&cell, &reg); err != nil {
			rows.Close()
			return d, err
		}
		fmt.Fprintf(h, "r%s=%d;", cell, reg)
		d.Regions[cell] = reg
	}
	rows.Close()
	d.Version = strconv.FormatUint(h.Sum64(), 36)
	return d, rows.Err()
}

// TollPlazas reads the active toll plazas.
func (s Store) TollPlazas(ctx context.Context) ([]mapmatch.Plaza, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, highway, system = 'CLOSED', osm_way_ids FROM toll_plazas WHERE state = 'ACTIVE' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (mapmatch.Plaza, error) {
		var p mapmatch.Plaza
		return p, r.Scan(&p.ID, &p.Network, &p.Closed, &p.WayIDs)
	})
}

// ImportTolls upserts toll plazas from CSV lines id,highway,osm_way_ids,system[,lat,lng]
// (way IDs separated by semicolons; a header line starting with id is skipped). It
// returns how many plazas it wrote. The plazas must also make a valid mapmatch.Tolls.
func (s Store) ImportTolls(ctx context.Context, r io.Reader) (int, error) {
	cr := csv.NewReader(r)
	cr.Comment, cr.FieldsPerRecord = '#', -1
	recs, err := cr.ReadAll()
	if err != nil {
		return 0, err
	}
	type row struct {
		p        mapmatch.Plaza
		lat, lng *float64
	}
	var all []row
	var plazas []mapmatch.Plaza
	for i, rec := range recs {
		if i == 0 && rec[0] == "id" {
			continue
		}
		if len(rec) < 4 {
			return 0, fmt.Errorf("line %d: want id,highway,osm_way_ids,system[,lat,lng]", i+1)
		}
		p := mapmatch.Plaza{ID: strings.TrimSpace(rec[0]), Network: strings.TrimSpace(rec[1])}
		switch strings.ToUpper(strings.TrimSpace(rec[3])) {
		case "OPEN":
		case "CLOSED":
			p.Closed = true
		default:
			return 0, fmt.Errorf("line %d: system %q is not OPEN or CLOSED", i+1, rec[3])
		}
		for w := range strings.SplitSeq(rec[2], ";") {
			id, err := strconv.ParseInt(strings.TrimSpace(w), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("line %d: way id %q", i+1, w)
			}
			p.WayIDs = append(p.WayIDs, id)
		}
		r := row{p: p}
		if len(rec) >= 6 {
			lat, err1 := strconv.ParseFloat(strings.TrimSpace(rec[4]), 64)
			lng, err2 := strconv.ParseFloat(strings.TrimSpace(rec[5]), 64)
			if err1 != nil || err2 != nil {
				return 0, fmt.Errorf("line %d: bad lat,lng", i+1)
			}
			r.lat, r.lng = &lat, &lng
		}
		all = append(all, r)
		plazas = append(plazas, p)
	}
	if _, err := mapmatch.NewTolls(plazas); err != nil {
		return 0, err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, r := range all {
			system := "OPEN"
			if r.p.Closed {
				system = "CLOSED"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO toll_plazas (id, highway, system, osm_way_ids, point)
				VALUES ($1, $2, $3, $4, CASE WHEN $5::float8 IS NULL THEN NULL
				  ELSE public.ST_SetSRID(public.ST_MakePoint($6::float8, $5::float8), 4326)::public.geography END)
				ON CONFLICT (id) DO UPDATE SET highway = excluded.highway, system = excluded.system,
				  osm_way_ids = excluded.osm_way_ids, point = excluded.point, state = 'ACTIVE'`,
				r.p.ID, r.p.Network, system, r.p.WayIDs, r.lat, r.lng); err != nil {
				return fmt.Errorf("plaza %s: %w", r.p.ID, err)
			}
		}
		return nil
	})
	return len(all), err
}

// LocalCity is the local seed: the Klang Valley as pricing's stand-in had it (a 55 km
// circle around central Kuala Lumpur) with KLIA as an airport zone.
type LocalCity struct {
	Regions int // dispatch regions, at most the partitions of dispatch.job.requested.v1
}

// SeedLocal writes the local city, zone and dispatch regions once; it reports false when
// a city already exists. ENV=local only (the caller checks).
func (s Store) SeedLocal(ctx context.Context, l LocalCity) (bool, error) {
	if l.Regions < 1 {
		return false, errors.New("seed: regions must be at least 1")
	}
	seeded := false
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO cities (code, name, tz, service_area, speed_factor_kmh)
			VALUES ('KUL', 'Klang Valley', 'Asia/Kuala_Lumpur',
			  public.ST_Multi(public.ST_Buffer(public.ST_SetSRID(public.ST_MakePoint(101.6869, 3.1390), 4326)::public.geography, 55000)::public.geometry)::public.geography,
			  25)
			ON CONFLICT (code) DO NOTHING`)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		seeded = true
		if _, err := tx.Exec(ctx, `INSERT INTO zones (id, city, kind, name, geom) VALUES ('KUL-KLIA', 'KUL', 'AIRPORT',
			'{"en":"KLIA","ms":"KLIA","zh":"吉隆坡国际机场"}',
			public.ST_Multi(public.ST_Buffer(public.ST_SetSRID(public.ST_MakePoint(101.7072, 2.7456), 4326)::public.geography, 4000)::public.geometry)::public.geography)`); err != nil {
			return err
		}
		var gj string
		if err := tx.QueryRow(ctx, `SELECT public.ST_AsGeoJSON(service_area) FROM cities WHERE code = 'KUL'`).Scan(&gj); err != nil {
			return err
		}
		area, err := zones.ParseGeoJSON([]byte(gj))
		if err != nil {
			return err
		}
		cells, err := zones.Cover(area, 5)
		if err != nil {
			return err
		}
		for _, c := range cells {
			if _, err := tx.Exec(ctx, `INSERT INTO dispatch_region_cells (cell5, city, region) VALUES ($1, 'KUL', $2)`,
				c, RegionOf(c, l.Regions)); err != nil {
				return err
			}
		}
		return nil
	})
	return seeded, err
}

// RegionOf spreads res-5 cells over n regions, as pricing's stand-in did, so dispatch's
// partitions see the same regions as before maps existed.
func RegionOf(cell5 string, n int) int {
	h := fnv.New32a()
	h.Write([]byte(cell5))
	return int(h.Sum32() % uint32(n))
}
