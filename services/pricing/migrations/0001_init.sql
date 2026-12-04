-- Pricing schema (pricing TSD §3; conventions §4 for outbox and processed_events).
-- Fare rules, fees and the surge curve are versioned parameter sets (internal/domain until
-- the parameter store exists), not tables.

CREATE TABLE quote_signing_keys (            -- public keys are kept forever for audits (TSD §5.2)
  kid          text PRIMARY KEY,
  public_key   bytea NOT NULL,
  state        text NOT NULL CHECK (state IN ('ACTIVE','RETIRED')),
  activated_at timestamptz NOT NULL,
  retired_at   timestamptz);

CREATE TABLE toll_rates (                     -- PRC-FR-06; plaza geometry is owned by maps
  id             uuid PRIMARY KEY,
  system         text NOT NULL CHECK (system IN ('OPEN','CLOSED')),
  entry_plaza_id text NOT NULL,
  exit_plaza_id  text,                        -- NULL for an open-system plaza
  vehicle_class  smallint NOT NULL,
  amount_minor   bigint NOT NULL CHECK (amount_minor >= 0),
  valid_from     timestamptz NOT NULL,
  valid_to       timestamptz,
  source         text NOT NULL);              -- e.g. the concessionaire's notice
CREATE UNIQUE INDEX toll_rates_key ON toll_rates (entry_plaza_id, coalesce(exit_plaza_id, ''), vehicle_class, valid_from);

CREATE TABLE promo_campaigns (
  id             uuid PRIMARY KEY,
  code           text UNIQUE,
  kind           text NOT NULL CHECK (kind IN ('PERCENT','FIXED')),
  value          bigint NOT NULL CHECK (value > 0),
  cap_minor      bigint,
  eligibility    jsonb NOT NULL DEFAULT '{}',  -- {"cities": [...], "tiers": [...]}
  uses_per_rider int NOT NULL DEFAULT 1,
  budget_minor   bigint NOT NULL,
  spent_minor    bigint NOT NULL DEFAULT 0,   -- reserved + consumed; may pass the budget only on the degraded path
  state          text NOT NULL CHECK (state IN ('DRAFT','ACTIVE','PAUSED','ENDED')),
  starts_at      timestamptz NOT NULL,
  ends_at        timestamptz NOT NULL,
  approved_by    text,
  created_by     text NOT NULL);

CREATE TABLE promo_redemptions (              -- one row per claimed quote that carries a promo
  quote_id            text PRIMARY KEY,
  request_id          text NOT NULL,
  trip_id             uuid,                   -- from TripRequested
  campaign_id         uuid NOT NULL REFERENCES promo_campaigns (id),
  rider_id            uuid NOT NULL,
  device_id           text,
  payment_fingerprint text,
  discount_minor      bigint NOT NULL,
  state               text NOT NULL CHECK (state IN ('RESERVED','CONSUMED','RELEASED')),
  over_budget         boolean NOT NULL DEFAULT false,
  created_at          timestamptz NOT NULL,
  settled_at          timestamptz);
CREATE INDEX promo_redemptions_rider ON promo_redemptions (campaign_id, rider_id) WHERE state <> 'RELEASED';
CREATE INDEX promo_redemptions_trip ON promo_redemptions (trip_id) WHERE trip_id IS NOT NULL;
CREATE INDEX promo_redemptions_orphans ON promo_redemptions (created_at) WHERE state = 'RESERVED' AND trip_id IS NULL;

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

CREATE FUNCTION outbox_notify() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN PERFORM pg_notify('outbox', ''); RETURN NULL; END $$;
CREATE TRIGGER outbox_notify AFTER INSERT ON outbox FOR EACH STATEMENT EXECUTE FUNCTION outbox_notify();

CREATE TABLE processed_events (
  consumer text NOT NULL, event_id uuid NOT NULL, processed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (consumer, event_id));
