-- Trip schema (trip TSD §3; conventions §4 for outbox, idempotency_keys, processed_events).

CREATE TYPE trip_state AS ENUM ('SEARCHING','DRIVER_ASSIGNED','DRIVER_ARRIVED','ON_TRIP',
  'COMPLETED_PENDING_FARE','COMPLETED','NO_DRIVER_FOUND','NO_SHOW','CANCELLED_BY_RIDER','CANCELLED_BY_OPS');

-- Range-partitioned by month on UUIDv7 boundaries (conventions §3): lookups by id prune to
-- one partition. trip_ensure_partitions() creates months ahead; the service runs it at
-- start and daily. There is no default partition: a missing month fails loudly.
CREATE TABLE trips (
  id               uuid NOT NULL,
  code             text NOT NULL,
  rider_id         uuid NOT NULL,
  driver_id        uuid,
  vehicle_id       uuid,
  state            trip_state NOT NULL,
  version          int  NOT NULL DEFAULT 0,
  search_round     int  NOT NULL DEFAULT 1,
  city             text NOT NULL,
  tier             text NOT NULL,
  region_id        int  NOT NULL,
  pickup_lat_e7    int NOT NULL, pickup_lng_e7 int NOT NULL, pickup_point_id uuid,
  dropoff_lat_e7   int NOT NULL, dropoff_lng_e7 int NOT NULL,
  quote_snapshot   bytea NOT NULL,
  upfront_fare_minor bigint NOT NULL,
  payment_method   text NOT NULL,
  payment_status   text NOT NULL DEFAULT 'PENDING',
  payment_action_deadline timestamptz,
  final_fare       bytea,
  final_fare_minor bigint,
  review_flags     text[] NOT NULL DEFAULT '{}',
  waiting_started_at timestamptz, started_at timestamptz, completed_at timestamptz,
  final_seq        bigint,
  cancel_actor     text, cancel_reason text, cancel_fee_minor bigint,
  created_at       timestamptz NOT NULL, updated_at timestamptz NOT NULL,
  PRIMARY KEY (id)
) PARTITION BY RANGE (id);
CREATE INDEX trips_rider_recent  ON trips (rider_id, id DESC);
CREATE INDEX trips_driver_recent ON trips (driver_id, id DESC);
CREATE INDEX trips_active ON trips (state) WHERE state IN ('SEARCHING','DRIVER_ASSIGNED','DRIVER_ARRIVED','ON_TRIP','COMPLETED_PENDING_FARE');

-- The smallest UUIDv7 of the instant ts: 48-bit Unix milliseconds, then zeros.
CREATE FUNCTION uuidv7_floor(ts timestamptz) RETURNS uuid LANGUAGE sql IMMUTABLE AS $$
  SELECT (lpad(to_hex((extract(epoch FROM ts) * 1000)::bigint), 12, '0') || '00000000000000000000')::uuid
$$;

CREATE FUNCTION trip_ensure_partitions(months_ahead int) RETURNS void LANGUAGE plpgsql AS $$
DECLARE m timestamptz;
BEGIN
  FOR i IN 0..months_ahead LOOP
    m := date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' + make_interval(months => i);
    EXECUTE format('CREATE TABLE IF NOT EXISTS %I PARTITION OF trips FOR VALUES FROM (%L) TO (%L)',
      'trips_' || to_char(m AT TIME ZONE 'UTC', 'YYYY_MM'), uuidv7_floor(m), uuidv7_floor(m + interval '1 month'));
  END LOOP;
END $$;
SELECT trip_ensure_partitions(3);

-- Cross-trip uniqueness rules live in small unpartitioned tables, because a unique index
-- on trips would have to include the partition key.
CREATE TABLE rider_active_trip (rider_id uuid PRIMARY KEY, trip_id uuid NOT NULL UNIQUE);         -- RID-BR-01
CREATE TABLE trip_codes (code text PRIMARY KEY, trip_id uuid NOT NULL UNIQUE);
CREATE TABLE trip_quotes (quote_id text PRIMARY KEY, trip_id uuid NOT NULL UNIQUE);
CREATE TABLE driver_active_assignment (                                                          -- NFR §3 invariant 1
  driver_id uuid PRIMARY KEY, trip_id uuid NOT NULL UNIQUE, assigned_at timestamptz NOT NULL);
CREATE TABLE rider_payment_blocks (rider_id uuid PRIMARY KEY, blocking_minor bigint NOT NULL);   -- PAY-BR-05

CREATE TABLE trip_events (
  trip_id uuid NOT NULL, seq int NOT NULL, type text NOT NULL, actor text NOT NULL,
  payload bytea, at timestamptz NOT NULL, PRIMARY KEY (trip_id, seq));

CREATE TABLE ratings (
  trip_id uuid NOT NULL, rater_role text NOT NULL, stars smallint NOT NULL CHECK (stars BETWEEN 1 AND 5),
  tags text[], comment text, created_at timestamptz NOT NULL, PRIMARY KEY (trip_id, rater_role));

CREATE TABLE outbox (
  id           uuid PRIMARY KEY,
  topic        text NOT NULL,
  msg_key      bytea NOT NULL,
  partition    int,
  ce_type      text NOT NULL,
  payload      bytea NOT NULL,
  headers      jsonb NOT NULL DEFAULT '{}',
  created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
  published_at timestamptz);
CREATE INDEX outbox_unpublished ON outbox (created_at, id) WHERE published_at IS NULL;

-- Wakes the relay at commit instead of waiting for its next poll.
CREATE FUNCTION outbox_notify() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN PERFORM pg_notify('outbox', ''); RETURN NULL; END $$;
CREATE TRIGGER outbox_notify AFTER INSERT ON outbox FOR EACH STATEMENT EXECUTE FUNCTION outbox_notify();

CREATE TABLE processed_events (
  consumer text NOT NULL, event_id uuid NOT NULL, processed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (consumer, event_id));

CREATE TABLE idempotency_keys (
  scope text NOT NULL, key text NOT NULL, request_hash bytea NOT NULL,
  response bytea, status text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (scope, key));
