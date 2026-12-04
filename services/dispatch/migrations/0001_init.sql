-- Dispatch schema (dispatch TSD §4; conventions §4 for outbox and processed_events).

-- One row per job: a newer search round replaces the row (the trip is the history).
CREATE TABLE jobs (
  job_id          uuid PRIMARY KEY,               -- = trip_id for rides
  job_type        text NOT NULL,                  -- RIDE (later DELIVERY)
  region_id       int  NOT NULL,
  search_round    int  NOT NULL,
  state           text NOT NULL CHECK (state IN ('SEARCHING','ASSIGNED','NO_DRIVER','CANCELLED')),
  priority        boolean NOT NULL DEFAULT false,
  tier            text NOT NULL, city text NOT NULL,
  pickup_lat_e7   int  NOT NULL, pickup_lng_e7 int NOT NULL,
  dropoff_lat_e7  int  NOT NULL, dropoff_lng_e7 int NOT NULL,
  payment_is_cash boolean NOT NULL,
  rider_id        uuid NOT NULL,
  excluded_driver_ids uuid[] NOT NULL DEFAULT '{}',
  requested_at    timestamptz NOT NULL,
  deadline_at     timestamptz NOT NULL,           -- requested + TRP-P-06
  est_earnings_sen bigint NOT NULL DEFAULT 0,     -- the offer's terms (DSP-FR-04)
  trip_distance_m int  NOT NULL DEFAULT 0,
  trip_duration_s int  NOT NULL DEFAULT 0,
  surge_x10       int  NOT NULL DEFAULT 10,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL);
CREATE INDEX jobs_open ON jobs (region_id) WHERE state = 'SEARCHING';
CREATE INDEX jobs_closed ON jobs (updated_at) WHERE state <> 'SEARCHING';

CREATE TABLE offers (
  offer_id      uuid PRIMARY KEY,
  job_id        uuid NOT NULL,
  search_round  int  NOT NULL,
  region_id     int  NOT NULL,
  driver_id     uuid NOT NULL,
  state         text NOT NULL CHECK (state IN ('OFFERED','ACCEPTING','ACCEPTED','DECLINED','EXPIRED','WITHDRAWN')),
  attempt       int  NOT NULL,
  created_at    timestamptz NOT NULL,
  delivered_at  timestamptz,
  hard_cap_at   timestamptz NOT NULL,             -- created + DSP-P-06
  expires_at    timestamptz NOT NULL,             -- min(delivered + DSP-P-05, hard cap); the hard cap until delivered
  accepting_at  timestamptz,
  closed_at     timestamptz,
  reason        text,
  pickup_eta_s  int  NOT NULL,
  score         double precision NOT NULL,
  params_version int NOT NULL,
  lock_ver      bigint NOT NULL,                  -- driver's state_ver after the offered CAS
  payload       bytea NOT NULL);                  -- the OfferCreated sent, for GetActiveOffer
-- Database guards behind the actor: one open offer per driver, one per job.
CREATE UNIQUE INDEX one_open_offer_per_driver ON offers (driver_id) WHERE state IN ('OFFERED','ACCEPTING');
CREATE UNIQUE INDEX one_open_offer_per_job ON offers (job_id) WHERE state IN ('OFFERED','ACCEPTING');
CREATE INDEX offers_by_job ON offers (job_id, search_round);
CREATE INDEX offers_closed ON offers (closed_at) WHERE closed_at IS NOT NULL;

-- Each search's ranked candidates (DSP-NFR-04), for ExplainJob; the lake gets the same
-- record from dispatch.decision.logged.v1.
CREATE TABLE decisions (
  job_id       uuid NOT NULL,
  search_round int  NOT NULL,
  search       int  NOT NULL,
  payload      bytea NOT NULL,                    -- rh.dispatch.v1.DecisionLogged
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (job_id, search_round, search));
CREATE INDEX decisions_created ON decisions (created_at);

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
