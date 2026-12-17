-- The stand-in payout rail (TSD §5.14), local only: the payees its name check knows, the
-- transfers it was given and what happened to each, in order.

CREATE TABLE sim_payees (
  bank_code text NOT NULL, account text NOT NULL, holder text NOT NULL,
  PRIMARY KEY (bank_code, account));

CREATE TABLE sim_payouts (
  ref text PRIMARY KEY,
  provider_ref text NOT NULL UNIQUE,
  bank_code text NOT NULL, account text NOT NULL, holder text NOT NULL,
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  fee_minor bigint NOT NULL DEFAULT 0,
  state text NOT NULL CHECK (state IN ('ACCEPTED','PAID','FAILED','RETURNED')),
  value_date date,
  submitted_at timestamptz NOT NULL);
CREATE INDEX sim_payouts_open ON sim_payouts (state) WHERE state IN ('ACCEPTED','PAID');

CREATE TABLE sim_payout_events (
  seq bigserial PRIMARY KEY,
  ref text NOT NULL REFERENCES sim_payouts (ref),
  state text NOT NULL, fee_minor bigint NOT NULL, reason text NOT NULL, value_date text NOT NULL,
  at timestamptz NOT NULL,
  UNIQUE (ref, state));
