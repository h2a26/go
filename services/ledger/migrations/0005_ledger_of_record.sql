-- Ledger of record (slice E1; payments-ledger TSD §5.12; ADR-0021 D5, D6).

-- Every journal is booked on a business day (MYT). late_for is the event's own day when
-- that day was already closed; reverses links a reversal to the journal it mirrors.
ALTER TABLE journal_transactions ADD COLUMN accounting_date text,
  ADD COLUMN late_for date,
  ADD COLUMN reverses uuid REFERENCES journal_transactions (id);
-- Existing journals are dated once from occurred_at. A type change rewrites the table as
-- its owner: it needs no UPDATE privilege (which the service's role does not have) and
-- fires no row trigger, so journals stay insert-only for the service.
ALTER TABLE journal_transactions ALTER COLUMN accounting_date TYPE date
  USING (occurred_at AT TIME ZONE 'Asia/Kuala_Lumpur')::date;
ALTER TABLE journal_transactions ALTER COLUMN accounting_date SET NOT NULL;
CREATE INDEX journal_by_accounting_date ON journal_transactions (accounting_date);
-- A journal is reversed at most once.
CREATE UNIQUE INDEX journal_reversed_once ON journal_transactions (reverses) WHERE reverses IS NOT NULL;

-- The close: one row. Posting reads it FOR SHARE, the day close takes it FOR UPDATE, so a
-- journal never lands on a day while that day closes.
CREATE TABLE ledger_period (
  id boolean PRIMARY KEY DEFAULT true CHECK (id),
  closed_through date);
INSERT INTO ledger_period (id) VALUES (true);

-- Closed days and their balances are final.
CREATE TABLE ledger_days (
  business_date date PRIMARY KEY,
  journals int NOT NULL, late_journals int NOT NULL,
  debits_minor bigint NOT NULL, credits_minor bigint NOT NULL CHECK (debits_minor = credits_minor),
  closed_at timestamptz NOT NULL);

-- Per account and closed day it moved: the day's debits and credits and the closing balance,
-- debit-positive.
CREATE TABLE account_balances_daily (
  account_id uuid NOT NULL REFERENCES accounts (id), business_date date NOT NULL,
  debits_minor bigint NOT NULL, credits_minor bigint NOT NULL, closing_minor bigint NOT NULL,
  PRIMARY KEY (account_id, business_date));
CREATE INDEX balances_daily_by_date ON account_balances_daily (business_date);

CREATE TRIGGER ledger_days_insert_only BEFORE UPDATE OR DELETE ON ledger_days
  FOR EACH ROW EXECUTE FUNCTION ledger_insert_only();
CREATE TRIGGER account_balances_daily_insert_only BEFORE UPDATE OR DELETE ON account_balances_daily
  FOR EACH ROW EXECUTE FUNCTION ledger_insert_only();
CREATE TRIGGER ledger_days_no_truncate BEFORE TRUNCATE ON ledger_days
  FOR EACH STATEMENT EXECUTE FUNCTION ledger_insert_only();
CREATE TRIGGER account_balances_daily_no_truncate BEFORE TRUNCATE ON account_balances_daily
  FOR EACH STATEMENT EXECUTE FUNCTION ledger_insert_only();
REVOKE UPDATE, DELETE, TRUNCATE ON ledger_days, account_balances_daily FROM CURRENT_USER;

-- Month close: proposed by one Finance user, approved by another (PAY-BR-22).
CREATE TABLE ledger_months (
  month date PRIMARY KEY CHECK (extract(day FROM month) = 1),
  state text NOT NULL CHECK (state IN ('PROPOSED', 'CLOSED')),
  proposed_by text NOT NULL, proposed_at timestamptz NOT NULL,
  approved_by text, approved_at timestamptz);

-- Manual journals and reversals (PAY-BR-21), four-eyes between Finance users.
CREATE TABLE adjustments (
  id uuid PRIMARY KEY,
  request_id text NOT NULL,
  kind text NOT NULL CHECK (kind IN ('MANUAL', 'REVERSAL')),
  state text NOT NULL CHECK (state IN ('PENDING', 'POSTED', 'REJECTED')),
  lines jsonb NOT NULL DEFAULT '[]',
  reverses_ref text,
  reason_code text NOT NULL,
  note text NOT NULL,
  proposed_by text NOT NULL, proposed_at timestamptz NOT NULL,
  decided_by text, decided_at timestamptz, decision_note text NOT NULL DEFAULT '',
  CHECK ((kind = 'REVERSAL') = (reverses_ref IS NOT NULL)),
  UNIQUE (proposed_by, request_id));
CREATE UNIQUE INDEX one_pending_reversal ON adjustments (reverses_ref) WHERE state = 'PENDING';
CREATE INDEX adjustments_by_state ON adjustments (state, proposed_at DESC);
