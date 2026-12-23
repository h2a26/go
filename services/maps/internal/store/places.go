package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/services/maps/internal/app"
)

const placeColumns = `id, kind, label, place_id, name, address, category,
	public.ST_Y(point::public.geometry), public.ST_X(point::public.geometry), last_used_at`

func scanPlace(r pgx.CollectableRow) (app.RiderPlace, error) {
	var p app.RiderPlace
	return p, r.Scan(&p.ID, &p.Kind, &p.Label, &p.PlaceID, &p.Name, &p.Address, &p.Category, &p.Point.Lat, &p.Point.Lng, &p.LastUsedAt)
}

// RiderPlaces implements app.Places: home, work, custom by label, then recent, latest first.
func (s Store) RiderPlaces(ctx context.Context, rider uuid.UUID) ([]app.RiderPlace, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+placeColumns+` FROM rider_places WHERE rider_id = $1
		ORDER BY array_position(ARRAY['HOME','WORK','CUSTOM','RECENT'], kind), lower(label), last_used_at DESC, id`, rider)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanPlace)
}

// SaveRiderPlace implements app.Places. HOME and WORK replace the one before; a CUSTOM place
// replaces the one with the same label; a RECENT place replaces the same place, and only the
// latest maxRecent stay.
func (s Store) SaveRiderPlace(ctx context.Context, rider uuid.UUID, p app.RiderPlace, maxCustom, maxRecent int) (app.RiderPlace, error) {
	var out app.RiderPlace
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// One save at a time per rider, so that two at once cannot pass the limits.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('rider_places:' || $1::text, 0))`, rider); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM rider_places WHERE rider_id = $1 AND kind = $2 AND CASE kind
			WHEN 'CUSTOM' THEN lower(label) = lower($3)
			WHEN 'RECENT' THEN CASE WHEN $4 <> '' THEN place_id = $4
				ELSE place_id = '' AND public.ST_DWithin(point, public.ST_SetSRID(public.ST_MakePoint($6, $5), 4326)::public.geography, 30) END
			ELSE true END`, rider, p.Kind, p.Label, p.PlaceID, p.Point.Lat, p.Point.Lng); err != nil {
			return err
		}
		if p.Kind == app.KindCustom {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM rider_places WHERE rider_id = $1 AND kind = 'CUSTOM'`, rider).Scan(&n); err != nil {
				return err
			}
			if n >= maxCustom {
				return app.ErrTooManyPlaces
			}
		}
		rows, err := tx.Query(ctx, `INSERT INTO rider_places (rider_id, id, kind, label, place_id, name, address, category, point, last_used_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, public.ST_SetSRID(public.ST_MakePoint($10, $9), 4326)::public.geography, $11)
			RETURNING `+placeColumns, rider, p.ID, p.Kind, p.Label, p.PlaceID, p.Name, p.Address, p.Category, p.Point.Lat, p.Point.Lng, p.LastUsedAt)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectExactlyOneRow(rows, scanPlace); err != nil {
			return err
		}
		if p.Kind != app.KindRecent {
			return nil
		}
		_, err = tx.Exec(ctx, `DELETE FROM rider_places WHERE rider_id = $1 AND kind = 'RECENT' AND id NOT IN (
			SELECT id FROM rider_places WHERE rider_id = $1 AND kind = 'RECENT' ORDER BY last_used_at DESC, id LIMIT $2)`, rider, maxRecent)
		return err
	})
	return out, err
}

// DeleteRiderPlace implements app.Places.
func (s Store) DeleteRiderPlace(ctx context.Context, rider, id uuid.UUID) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM rider_places WHERE rider_id = $1 AND id = $2`, rider, id)
	return err
}
