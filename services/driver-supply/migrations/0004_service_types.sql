-- Service types (SVC FSD, ADR-0020): the vehicle model catalog, a vehicle's model and
-- colour from fixed lists, driver quality for driver rules, and who holds which type.

CREATE TABLE vehicle_models (                         -- reference data; the ID is also the picture key
  id           text PRIMARY KEY CHECK (id ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
  make         text NOT NULL,
  model        text NOT NULL,
  body         text NOT NULL CHECK (body IN ('SEDAN', 'HATCH', 'MPV', 'SUV', 'PICKUP', 'VAN')),
  segment      text NOT NULL DEFAULT '',
  seat_options smallint[] NOT NULL,                   -- passenger seats with belts
  has_picture  boolean NOT NULL DEFAULT false,         -- design/cars/out/<id>/ exists
  state        text NOT NULL DEFAULT 'ACTIVE' CHECK (state IN ('PENDING_APPROVAL', 'ACTIVE', 'RETIRED')),
  proposed_by  text NOT NULL,
  approved_by  text,
  updated_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (make, model));

-- Launch catalog: the nine pictured models (design/cars/models.json), the rest of the
-- 6 Seats and Plus lists in domain.SixSeatsModels and domain.PlusModels, and common cars.
INSERT INTO vehicle_models (id, make, model, body, segment, seat_options, has_picture, proposed_by, approved_by) VALUES
  ('perodua-bezza',      'Perodua',    'Bezza',   'SEDAN',  'A',   '{4}', true,  'seed', 'seed'),
  ('perodua-myvi',       'Perodua',    'Myvi',    'HATCH',  'B',   '{4}', true,  'seed', 'seed'),
  ('proton-saga',        'Proton',     'Saga',    'SEDAN',  'A',   '{4}', true,  'seed', 'seed'),
  ('perodua-alza',       'Perodua',    'Alza',    'MPV',    'MPV', '{6}', true,  'seed', 'seed'),
  ('toyota-veloz',       'Toyota',     'Veloz',   'MPV',    'MPV', '{6}', true,  'seed', 'seed'),
  ('mitsubishi-xpander', 'Mitsubishi', 'Xpander', 'MPV',    'MPV', '{6}', true,  'seed', 'seed'),
  ('honda-civic',        'Honda',      'Civic',   'SEDAN',  'C',   '{4}', true,  'seed', 'seed'),
  ('toyota-corolla',     'Toyota',     'Corolla', 'SEDAN',  'C',   '{4}', true,  'seed', 'seed'),
  ('mazda-3',            'Mazda',      '3',       'SEDAN',  'C',   '{4}', true,  'seed', 'seed'),
  ('proton-exora',       'Proton',     'Exora',   'MPV',    'MPV', '{6}', false, 'seed', 'seed'),
  ('toyota-innova',      'Toyota',     'Innova',  'MPV',    'MPV', '{6}', false, 'seed', 'seed'),
  ('perodua-aruz',       'Perodua',    'Aruz',    'SUV',    'SUV', '{6}', false, 'seed', 'seed'),
  ('honda-city',         'Honda',      'City',    'SEDAN',  'B',   '{4}', false, 'seed', 'seed'),
  ('toyota-vios',        'Toyota',     'Vios',    'SEDAN',  'B',   '{4}', false, 'seed', 'seed'),
  ('proton-x50',         'Proton',     'X50',     'SUV',    'B',   '{4}', false, 'seed', 'seed'),
  ('proton-x70',         'Proton',     'X70',     'SUV',    'C',   '{4}', false, 'seed', 'seed'),
  ('honda-cr-v',         'Honda',      'CR-V',    'SUV',    'C',   '{4}', false, 'seed', 'seed'),
  ('toyota-camry',       'Toyota',     'Camry',   'SEDAN',  'D',   '{4}', false, 'seed', 'seed'),
  ('perodua-axia',       'Perodua',    'Axia',    'HATCH',  'A',   '{4}', false, 'seed', 'seed'),
  ('proton-persona',     'Proton',     'Persona', 'SEDAN',  'B',   '{4}', false, 'seed', 'seed'),
  ('proton-iriz',        'Proton',     'Iriz',    'HATCH',  'B',   '{4}', false, 'seed', 'seed'),
  ('nissan-almera',      'Nissan',     'Almera',  'SEDAN',  'B',   '{4}', false, 'seed', 'seed'),
  ('toyota-hilux',       'Toyota',     'Hilux',   'PICKUP', '',    '{4}', false, 'seed', 'seed');

ALTER TABLE vehicles
  ADD COLUMN model_id      text REFERENCES vehicle_models,   -- null: typed as "not listed", or added before the catalog
  ADD COLUMN colour_code   text CHECK (colour_code IN ('WHITE', 'SILVER', 'GREY', 'BLACK', 'RED', 'BLUE', 'BROWN', 'GREEN', 'OTHER')),
  ADD COLUMN rules_version text;                              -- the service_rules version behind tiers

CREATE TABLE driver_quality (                         -- what driver rules read (SVC-BR-03)
  driver_id   uuid PRIMARY KEY,
  rating_avg  real NOT NULL DEFAULT 0,                -- last DRV-P-06 rated trips, rider-fault trips excluded
  rated_trips int NOT NULL DEFAULT 0,
  cancel_rate real NOT NULL DEFAULT 0,                -- driver cancellations after accept, last 7 days
  updated_at  timestamptz NOT NULL);

CREATE TABLE driver_service_types (                   -- SVC-BR-04, one row per driver and type
  driver_id     uuid NOT NULL REFERENCES drivers,
  tier          text NOT NULL,
  held          boolean NOT NULL,
  switched_off  boolean NOT NULL DEFAULT false,
  failing       jsonb NOT NULL DEFAULT '[]',          -- [{rule, needed, actual}], shown to the driver
  rules_version text NOT NULL,
  since         timestamptz NOT NULL,                 -- when held last changed
  evaluated_at  timestamptz NOT NULL,
  PRIMARY KEY (driver_id, tier));

CREATE TABLE service_type_runs (                      -- one weekly re-assessment per due time (SVC-P-08)
  due_at      timestamptz PRIMARY KEY,
  started_at  timestamptz NOT NULL,
  finished_at timestamptz,
  drivers     int NOT NULL DEFAULT 0,
  changed     int NOT NULL DEFAULT 0);
