-- Riders' own places (maps TSD §3, RID-FR-08). P1: home and work addresses.
-- place_id is the source and its ID (osm:way:123), empty for a pin set by hand.
CREATE TABLE rider_places (
  rider_id uuid NOT NULL,
  id uuid NOT NULL,
  kind text NOT NULL CHECK (kind IN ('HOME', 'WORK', 'CUSTOM', 'RECENT')),
  label text NOT NULL DEFAULT '',
  place_id text NOT NULL DEFAULT '',
  name text NOT NULL,
  address text NOT NULL DEFAULT '',
  category text NOT NULL DEFAULT 'OTHER',
  point public.geography(Point, 4326) NOT NULL,
  last_used_at timestamptz NOT NULL,
  PRIMARY KEY (rider_id, id)
);
CREATE UNIQUE INDEX rider_places_one_home_and_work ON rider_places (rider_id, kind) WHERE kind IN ('HOME', 'WORK');
