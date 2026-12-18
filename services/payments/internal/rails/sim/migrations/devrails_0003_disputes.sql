-- The stand-in PSP's disputes (TSD §5.15, slice E4b), local only: the cases its sandbox
-- opened, their feed, and the chargeback debits and reversals settled in its batches.
ALTER TABLE sim_psp_operations DROP CONSTRAINT sim_psp_operations_kind_check,
  ADD CONSTRAINT sim_psp_operations_kind_check CHECK (kind IN ('PAYMENT','REFUND','CHARGEBACK','CHARGEBACK_REVERSAL'));
-- A chargeback's dispute fee, settled on the same line.
ALTER TABLE sim_psp_operations ADD COLUMN fee_minor bigint NOT NULL DEFAULT 0;

CREATE TABLE sim_disputes (
  rail text NOT NULL, case_id text PRIMARY KEY,
  payment_ref text NOT NULL,
  amount_minor bigint NOT NULL CHECK (amount_minor > 0), fee_minor bigint NOT NULL,
  reason text NOT NULL,
  outcome text NOT NULL CHECK (outcome IN ('WIN','LOSE')),   -- what contesting it will bring
  state text NOT NULL CHECK (state IN ('OPEN','SUBMITTED','ACCEPTED','WON','LOST')),
  due_at timestamptz NOT NULL, decide_at timestamptz, opened_at timestamptz NOT NULL,
  UNIQUE (rail, payment_ref));

CREATE TABLE sim_dispute_events (
  seq bigserial PRIMARY KEY,
  rail text NOT NULL, case_id text NOT NULL REFERENCES sim_disputes (case_id),
  state text NOT NULL, at timestamptz NOT NULL,
  UNIQUE (case_id, state));
