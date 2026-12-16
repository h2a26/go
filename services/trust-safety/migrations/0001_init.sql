-- Trust-safety schema (trust-safety TSD §3), slice T1: cases and their timeline, risk flags
-- and share links. Evidence, legal holds, ride checks, blocks and the data-request log come
-- with their slices (TSD §13.1).

CREATE TABLE cases (
  id uuid PRIMARY KEY, kind text NOT NULL, priority smallint NOT NULL CHECK (priority BETWEEN 1 AND 4),
  state text NOT NULL, trip_id uuid, subject_rider_id uuid, subject_driver_id uuid,
  sla_ack_by timestamptz NOT NULL, sla_resolve_by timestamptz NOT NULL, assignee text,
  opened_at timestamptz NOT NULL, acked_at timestamptz, resolved_at timestamptz, resolution_code text,
  escalated_at timestamptz, params_version text NOT NULL, version int NOT NULL DEFAULT 1);
CREATE INDEX cases_queue ON cases (priority, opened_at) WHERE state <> 'RESOLVED';
CREATE INDEX cases_ack_due ON cases (sla_ack_by) WHERE acked_at IS NULL AND escalated_at IS NULL AND state <> 'RESOLVED';
CREATE UNIQUE INDEX one_open_sos_per_trip ON cases (trip_id) WHERE kind = 'SOS' AND state <> 'RESOLVED';

-- The case timeline; append-only (corrections are new entries).
CREATE TABLE case_events (case_id uuid NOT NULL REFERENCES cases (id), seq int NOT NULL, type text NOT NULL,
  actor text NOT NULL, text text NOT NULL DEFAULT '', at timestamptz NOT NULL, PRIMARY KEY (case_id, seq));

CREATE TABLE risk_flags (
  id uuid PRIMARY KEY, subject_type text NOT NULL, subject_id text NOT NULL, flag text NOT NULL,
  severity smallint NOT NULL DEFAULT 1, source text NOT NULL, case_id uuid REFERENCES cases (id), action text NOT NULL,
  reason text NOT NULL, actor text NOT NULL, expires_at timestamptz, cleared_by text, cleared_at timestamptz,
  created_at timestamptz NOT NULL);
CREATE INDEX risk_flags_subject ON risk_flags (subject_type, subject_id) WHERE cleared_by IS NULL;

-- Source of truth for share links; only the token's hash is stored. expires_at is set to
-- trip end + SAF-P-02 when the trip ends (NULL while it runs).
CREATE TABLE share_links (token_hash bytea PRIMARY KEY, trip_id uuid NOT NULL, owner_user_id uuid NOT NULL,
  expires_at timestamptz, revoked_at timestamptz, created_at timestamptz NOT NULL);
CREATE UNIQUE INDEX share_links_live ON share_links (trip_id, owner_user_id) WHERE revoked_at IS NULL;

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
