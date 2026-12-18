-- Slice E3b (TSD §5.14, PAY-BR-28..30): daily payout batches, one payout per driver and
-- day, holds, and the payout rail's event cursor. A payout is a payment instruction
-- (kind PAYOUT) whose rail reference is the instruction's ID; the bank lines it causes are
-- matched to the instruction, not posted (the ledger posts payouts from their events).

ALTER TABLE payment_instructions DROP CONSTRAINT payment_instructions_kind_check,
  ADD CONSTRAINT payment_instructions_kind_check CHECK (kind IN ('CAPTURE','MIT_CHARGE','REFUND','PAYOUT'));
ALTER TABLE payment_instructions DROP CONSTRAINT payment_instructions_source_type_check,
  ADD CONSTRAINT payment_instructions_source_type_check CHECK (source_type IN ('CHARGE','REFUND','PAYOUT'));
ALTER TABLE payment_instructions DROP CONSTRAINT payment_instructions_state_check,
  ADD CONSTRAINT payment_instructions_state_check
    CHECK (state IN ('CREATED','SUBMITTED','ACCEPTED','SETTLED','FAILED','RETURNED'));
-- A transfer sent from one of the platform's own bank accounts (a payout, later a
-- bank-transfer refund; not a card refund, which the PSP settles): that account, the rail's
-- fee, and the bank lines of the transfer, its fee and a return.
ALTER TABLE payment_instructions ADD COLUMN from_account text, ADD COLUMN fee_minor bigint, ADD COLUMN bank_ref text,
  ADD COLUMN fee_bank_ref text, ADD COLUMN return_bank_ref text;
CREATE INDEX instruction_to_send ON payment_instructions (created_at) WHERE state = 'CREATED';
ALTER TABLE bank_lines ADD COLUMN instruction_id uuid;

CREATE TABLE payout_batches (
  day date PRIMARY KEY,
  drivers int NOT NULL, created int NOT NULL, skipped int NOT NULL,
  amount_minor bigint NOT NULL, netting_minor bigint NOT NULL,
  created_at timestamptz NOT NULL);

CREATE TABLE payouts (
  id uuid PRIMARY KEY,
  driver_id uuid NOT NULL,
  day date NOT NULL,
  available_minor bigint NOT NULL CHECK (available_minor > 0),
  netting_minor bigint NOT NULL CHECK (netting_minor >= 0),
  amount_minor bigint NOT NULL CHECK (amount_minor >= 0),
  state text NOT NULL CHECK (state IN ('SKIPPED','NETTED','CREATED','SUBMITTED','PAID','FAILED','RETURNED','CANCELLED')),
  skip_reason text CHECK (skip_reason IN ('BELOW_MINIMUM','NO_ACCOUNT','COOL_OFF','HOLD')),
  failure_reason text,
  bank_account_id uuid REFERENCES bank_accounts (id),
  instruction_id uuid,
  fee_minor bigint,
  value_date date,
  created_at timestamptz NOT NULL,
  paid_at timestamptz,
  updated_at timestamptz NOT NULL,
  UNIQUE (driver_id, day));
CREATE INDEX payouts_by_day ON payouts (day, driver_id);
CREATE INDEX payouts_by_driver ON payouts (driver_id, day DESC);

CREATE TABLE payout_holds (
  id uuid PRIMARY KEY,
  driver_id uuid NOT NULL,
  source text NOT NULL CHECK (source IN ('FINANCE','SAFETY','RISK')),
  reason text NOT NULL, note text NOT NULL DEFAULT '',
  placed_by text NOT NULL, placed_at timestamptz NOT NULL,
  state text NOT NULL CHECK (state IN ('OPEN','RELEASE_REQUESTED','RELEASED')),
  release_requested_by text, release_note text, release_requested_at timestamptz,
  released_by text, released_at timestamptz,
  external_ref text,
  UNIQUE (source, external_ref));
CREATE INDEX payout_holds_active ON payout_holds (driver_id) WHERE state <> 'RELEASED';

-- How far each payout rail's event feed has been read.
CREATE TABLE payout_cursor (rail text PRIMARY KEY, after_seq bigint NOT NULL);
