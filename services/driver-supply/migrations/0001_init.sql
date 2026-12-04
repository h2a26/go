-- Driver-supply schema (driver-supply TSD §3; conventions §4 for outbox and processed_events).

CREATE TABLE drivers (
  id                uuid PRIMARY KEY,                -- = identity user_id
  status            text NOT NULL CHECK (status IN ('SIGNED_UP','DOCUMENTS_PENDING','IN_REVIEW','APPROVED',
                      'ACTIVE','SUSPENDED','REJECTED','DEACTIVATED')),
  city              text NOT NULL DEFAULT '',
  display_name      text NOT NULL DEFAULT '',
  photo_key         text,
  legal_name_enc    bytea, ic_number_enc bytea, ic_bidx bytea,   -- P0: field encryption + blind index
  accept_cash       boolean NOT NULL DEFAULT true,
  active_vehicle_id uuid,
  training_done_at  timestamptz,
  terms_version     text NOT NULL DEFAULT '',
  last_liveness_at  timestamptz,
  version           int NOT NULL DEFAULT 0,
  created_at        timestamptz NOT NULL,
  updated_at        timestamptz NOT NULL);
-- One driver account per person.
CREATE UNIQUE INDEX drivers_ic ON drivers (ic_bidx) WHERE status <> 'DEACTIVATED';

CREATE TABLE vehicles (
  id         uuid PRIMARY KEY,
  driver_id  uuid NOT NULL REFERENCES drivers,
  plate_norm text NOT NULL,
  make text NOT NULL DEFAULT '', model text NOT NULL DEFAULT '', colour text NOT NULL DEFAULT '',
  year       smallint NOT NULL, seats smallint NOT NULL,
  tiers      text[] NOT NULL,                        -- derived from age and seats (§5.1)
  state      text NOT NULL CHECK (state IN ('PENDING','ACTIVE','INACTIVE')),
  created_at timestamptz NOT NULL);
CREATE INDEX vehicles_driver ON vehicles (driver_id);
CREATE UNIQUE INDEX vehicles_plate_active ON vehicles (plate_norm) WHERE state = 'ACTIVE';

CREATE TABLE documents (
  id                 uuid PRIMARY KEY,
  driver_id          uuid NOT NULL REFERENCES drivers,
  vehicle_id         uuid REFERENCES vehicles,
  kind               text NOT NULL,
  s3_key             text,                           -- set once uploads go to S3
  number_enc         bytea,
  expires_on         date,
  state              text NOT NULL CHECK (state IN ('UPLOADED','AUTO_PASSED','AUTO_FAILED','APPROVED','REJECTED','EXPIRED','SUPERSEDED')),
  checks             jsonb NOT NULL DEFAULT '{}',
  reviewed_by        text,
  reject_reason_code text,
  created_at         timestamptz NOT NULL);
CREATE INDEX documents_driver ON documents (driver_id);
CREATE INDEX documents_expiry ON documents (expires_on) WHERE state = 'APPROVED' AND expires_on IS NOT NULL;
CREATE INDEX documents_review ON documents (created_at) WHERE state = 'UPLOADED';

CREATE TABLE document_reminders (
  document_id uuid NOT NULL REFERENCES documents, days int NOT NULL, sent_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (document_id, days));

CREATE TABLE online_sessions (
  id              uuid PRIMARY KEY,
  driver_id       uuid NOT NULL REFERENCES drivers,
  vehicle_id      uuid NOT NULL REFERENCES vehicles,
  device_id       text NOT NULL,
  tier_mask       int NOT NULL,
  cash_ok         boolean NOT NULL,
  started_at      timestamptz NOT NULL,
  ended_at        timestamptz,
  end_reason      text,
  pending_offline boolean NOT NULL DEFAULT false);
CREATE UNIQUE INDEX one_open_session ON online_sessions (driver_id) WHERE ended_at IS NULL;
CREATE INDEX online_sessions_driver_day ON online_sessions (driver_id, started_at);

CREATE TABLE online_hours_daily (
  driver_id uuid NOT NULL, day date NOT NULL, seconds int NOT NULL, PRIMARY KEY (driver_id, day));

CREATE TABLE driver_actions (                         -- append-only
  id                uuid PRIMARY KEY,
  driver_id         uuid NOT NULL REFERENCES drivers,
  action            text NOT NULL CHECK (action IN ('SUSPEND','REACTIVATE','DEACTIVATE')),
  reason_code       text NOT NULL,
  evidence_category text NOT NULL,
  case_id           uuid,
  actor             text NOT NULL,
  appeal_until      timestamptz,
  resolves_action_id uuid REFERENCES driver_actions,  -- a REACTIVATE closes the SUSPEND it names
  created_at        timestamptz NOT NULL);
CREATE INDEX driver_actions_driver ON driver_actions (driver_id, created_at);
CREATE UNIQUE INDEX driver_actions_resolves ON driver_actions (resolves_action_id) WHERE resolves_action_id IS NOT NULL;

CREATE TABLE appeals (
  id uuid PRIMARY KEY, action_id uuid NOT NULL REFERENCES driver_actions, text text, attachments text[],
  state text NOT NULL, decided_by text, decision_note text, created_at timestamptz NOT NULL);

CREATE TABLE liveness_checks (
  id         uuid PRIMARY KEY,
  driver_id  uuid NOT NULL REFERENCES drivers,
  device_id  text,
  purpose    text NOT NULL CHECK (purpose IN ('PERIODIC','RANDOM','NEW_DEVICE')),
  vendor_ref text NOT NULL,
  result     text NOT NULL CHECK (result IN ('PENDING','PASSED','FAILED')),
  score      real,
  selfie_key text,                                    -- selfie deleted after 30 days (REG-03)
  at         timestamptz NOT NULL,
  decided_at timestamptz);

CREATE TABLE driver_debt (                            -- local copy of payments' DriverDebtStatusChanged
  driver_id uuid PRIMARY KEY, cash_allowed boolean NOT NULL, online_blocked boolean NOT NULL,
  updated_at timestamptz NOT NULL);

CREATE TABLE risk_flags_local (                       -- local copy of RiskFlagged, for when CheckRisk is down (§6)
  flag_id uuid PRIMARY KEY, subject_type text NOT NULL, subject_id text NOT NULL, flag text NOT NULL,
  action text NOT NULL, cleared boolean NOT NULL DEFAULT false, updated_at timestamptz NOT NULL);
CREATE INDEX risk_flags_local_subject ON risk_flags_local (subject_type, subject_id) WHERE NOT cleared;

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
