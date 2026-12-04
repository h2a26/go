-- Identity schema (identity TSD §3; conventions §4 for outbox and processed_events).

CREATE TABLE users (
  id         uuid PRIMARY KEY,
  role       text NOT NULL CHECK (role IN ('RIDER','DRIVER')),   -- one phone may hold one of each
  phone_enc  bytea NOT NULL,                                       -- field encryption (KMS in production)
  phone_bidx bytea NOT NULL,                                       -- HMAC blind index
  status     text NOT NULL CHECK (status IN ('ACTIVE','LOCKED','PENDING_DELETION','DELETED')),
  lang       text NOT NULL DEFAULT 'ms',
  created_at timestamptz NOT NULL,
  deleted_at timestamptz);
CREATE UNIQUE INDEX users_phone_role ON users (phone_bidx, role) WHERE status <> 'DELETED';

CREATE TABLE profiles (
  user_id uuid PRIMARY KEY REFERENCES users, name text, email_enc bytea,
  emergency_contacts_enc bytea, updated_at timestamptz NOT NULL);

CREATE TABLE devices (
  id          text NOT NULL,
  user_id     uuid NOT NULL REFERENCES users,
  platform    text NOT NULL,
  model       text,
  app_version text,
  attestation text NOT NULL CHECK (attestation IN ('PASSED','FAILED','UNKNOWN')),
  attested_at timestamptz,
  confirmed   boolean NOT NULL,                                    -- drivers: liveness confirmed (§5.4)
  first_seen  timestamptz NOT NULL,
  last_seen   timestamptz NOT NULL,
  PRIMARY KEY (user_id, id));

CREATE TABLE token_families (                                      -- one per signed-in device session
  id            uuid PRIMARY KEY,
  user_id       uuid NOT NULL REFERENCES users,
  device_id     text NOT NULL,
  created_at    timestamptz NOT NULL,
  expires_at    timestamptz NOT NULL,
  revoked_at    timestamptz,
  revoke_reason text);
CREATE INDEX token_families_user ON token_families (user_id, created_at) WHERE revoked_at IS NULL;

CREATE TABLE refresh_tokens (
  hash        bytea PRIMARY KEY,                                   -- SHA-256 of the opaque 256-bit token
  family_id   uuid NOT NULL REFERENCES token_families,
  parent_hash bytea,
  issued_at   timestamptz NOT NULL,
  used_at     timestamptz,
  expires_at  timestamptz NOT NULL);
CREATE INDEX refresh_tokens_family ON refresh_tokens (family_id);

CREATE TABLE signing_keys (
  kid         text PRIMARY KEY,
  alg         text NOT NULL,
  public_jwk  jsonb NOT NULL,
  private_enc bytea NOT NULL,
  state       text NOT NULL CHECK (state IN ('PUBLISHED','ACTIVE','RETIRING','RETIRED')),
  publish_at  timestamptz NOT NULL,
  activate_at timestamptz NOT NULL,
  retire_at   timestamptz);
-- At most one key signs at a time.
CREATE UNIQUE INDEX signing_keys_one_active ON signing_keys ((true)) WHERE state = 'ACTIVE';

CREATE TABLE consents (
  user_id uuid NOT NULL REFERENCES users, doc text NOT NULL, version text NOT NULL,
  accepted_at timestamptz NOT NULL, withdrawn_at timestamptz, PRIMARY KEY (user_id, doc, version));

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
