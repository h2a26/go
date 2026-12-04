-- Payments schema (payments-ledger TSD §3.1), core money path only: methods, trip charges,
-- rider unpaid balances and driver debt status. Refunds, chargebacks, payouts, bank
-- accounts, e-invoices and settlement files come with their features.

CREATE TABLE setup_sessions (
  id uuid PRIMARY KEY, owner_id uuid NOT NULL, owner_type text NOT NULL, kind text NOT NULL,
  psp text NOT NULL, psp_session text NOT NULL, state text NOT NULL,           -- OPEN | CONFIRMED
  method_id uuid, expires_at timestamptz NOT NULL, created_at timestamptz NOT NULL);

CREATE TABLE payment_methods (
  id uuid PRIMARY KEY, owner_id uuid NOT NULL, owner_type text NOT NULL,
  psp text NOT NULL, psp_token bytea NOT NULL,                                -- the PSP's token, never a card number
  kind text NOT NULL, brand text, last4 text, exp_month smallint, exp_year smallint, fingerprint text,
  caps jsonb NOT NULL, state text NOT NULL,                                   -- ACTIVE | REMOVED
  is_default boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL);
CREATE INDEX payment_methods_owner ON payment_methods (owner_id) WHERE state = 'ACTIVE';
CREATE UNIQUE INDEX one_default_method ON payment_methods (owner_id) WHERE is_default AND state = 'ACTIVE';

CREATE TABLE charges (
  id uuid PRIMARY KEY, trip_id uuid, rider_id uuid NOT NULL, method_id uuid,
  purpose text NOT NULL,          -- TRIP | TRIP_DIFF | CANCEL_FEE | RIDER_SETTLEMENT
  state text NOT NULL,            -- TSD §5.1
  requested_minor bigint NOT NULL DEFAULT 0,                                  -- the upfront total a hold is sized from
  authorised_minor bigint NOT NULL DEFAULT 0, captured_minor bigint NOT NULL DEFAULT 0,
  refunded_minor bigint NOT NULL DEFAULT 0, final_minor bigint,
  idempotency_key text NOT NULL UNIQUE,
  psp text, psp_ref text, auth_expires_at timestamptz, attempts int NOT NULL DEFAULT 0, failure_code text,
  version int NOT NULL DEFAULT 0, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE UNIQUE INDEX one_charge_per_trip_purpose ON charges (trip_id, purpose) WHERE trip_id IS NOT NULL; -- invariant 4

CREATE TABLE charge_attempts (charge_id uuid NOT NULL, n int NOT NULL, op text NOT NULL,
  result text NOT NULL, psp_code text, at timestamptz NOT NULL, PRIMARY KEY (charge_id, n));

CREATE TABLE rider_outstanding (
  trip_id uuid PRIMARY KEY, rider_id uuid NOT NULL,
  kind text NOT NULL,             -- FAILED_CHARGE (CARRIED_FEE comes with carried fees)
  amount_minor bigint NOT NULL,
  state text NOT NULL,            -- OPEN | COLLECTING | SETTLED
  collecting_charge_id uuid, opened_at timestamptz NOT NULL, closed_at timestamptz);
CREATE INDEX rider_outstanding_open ON rider_outstanding (rider_id) WHERE state IN ('OPEN','COLLECTING');

CREATE TABLE driver_debt_status (
  driver_id uuid PRIMARY KEY, net_debt_minor bigint NOT NULL,
  over_limit_since timestamptz, cash_allowed boolean NOT NULL, online_blocked boolean NOT NULL,
  ledger_txn_seen uuid NOT NULL, updated_at timestamptz NOT NULL);
CREATE INDEX driver_debt_over_limit ON driver_debt_status (over_limit_since) WHERE over_limit_since IS NOT NULL;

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

CREATE TABLE idempotency_keys (
  scope text NOT NULL, key text NOT NULL, request_hash bytea NOT NULL,
  response bytea, status text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (scope, key));
