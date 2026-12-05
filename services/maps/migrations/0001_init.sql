-- maps schema (maps TSD §3), in the platform database. PostGIS lives in public.
-- Built: cities, zones, dispatch-region cells and toll plazas. Pickup points, overrides,
-- rider places and tile versions are not built yet (TSD §12).

CREATE TABLE cities (
  code text PRIMARY KEY,
  name text NOT NULL,
  tz text NOT NULL,
  service_area public.geography(MultiPolygon, 4326) NOT NULL,
  speed_factor_kmh real NOT NULL CHECK (speed_factor_kmh > 0)   -- straight-line fallback ETA (TSD §6)
);

-- Readable IDs (KUL-KLIA): pricing's surcharge parameters are keyed by them.
CREATE TABLE zones (
  id text PRIMARY KEY,
  city text NOT NULL REFERENCES cities,
  kind text NOT NULL CHECK (kind IN ('AIRPORT', 'RESTRICTED_PICKUP', 'SURCHARGE', 'HOLDING_AREA')),
  name jsonb NOT NULL,                              -- {ms, en, zh}
  geom public.geography(MultiPolygon, 4326) NOT NULL,
  rules jsonb NOT NULL DEFAULT '{}',
  version int NOT NULL DEFAULT 1,
  state text NOT NULL DEFAULT 'ACTIVE' CHECK (state IN ('DRAFT', 'ACTIVE', 'RETIRED')),
  valid_from timestamptz NOT NULL DEFAULT now(),
  valid_to timestamptz
);
CREATE INDEX zones_geom ON zones USING gist (geom);

-- DISPATCH_REGION zones as their H3 res-5 cells (ADR-0009): maps owns the shape and ID,
-- dispatch owns region → partition (dispatch TSD §2).
CREATE TABLE dispatch_region_cells (
  cell5 text PRIMARY KEY,
  city text NOT NULL REFERENCES cities,
  region int NOT NULL CHECK (region >= 0)
);

-- Geometry only; rates live in pricing (toll_rates). A plaza is the OSM ways it sits on.
CREATE TABLE toll_plazas (
  id text PRIMARY KEY,
  highway text NOT NULL,                            -- the network: closed systems pair within it
  system text NOT NULL CHECK (system IN ('OPEN', 'CLOSED')),
  osm_way_ids bigint[] NOT NULL CHECK (cardinality(osm_way_ids) > 0),
  direction text,
  point public.geography(Point, 4326),
  state text NOT NULL DEFAULT 'ACTIVE' CHECK (state IN ('ACTIVE', 'RETIRED'))
);
