-- Slice E2 (payments-ledger TSD §5.13, ADR-0021 D2, D7): payment instructions, settlement
-- batches and bank lines as imported, what payments expects the ledger to post, and
-- reconciliation breaks.

CREATE TABLE payment_instructions (
  id uuid PRIMARY KEY,
  kind text NOT NULL CHECK (kind IN ('CAPTURE','MIT_CHARGE','REFUND')),
  direction text NOT NULL CHECK (direction IN ('IN','OUT')),
  rail text NOT NULL, party_type text NOT NULL, party_id uuid NOT NULL,
  amount_minor bigint NOT NULL CHECK (amount_minor > 0), currency char(3) NOT NULL DEFAULT 'MYR',
  idempotency_key text NOT NULL UNIQUE,
  source_type text NOT NULL CHECK (source_type IN ('CHARGE','REFUND')), source_id uuid NOT NULL,
  ledger_ref text NOT NULL,
  state text NOT NULL CHECK (state IN ('SUBMITTED','ACCEPTED','SETTLED','FAILED')),
  provider_ref text, failure_code text, accepted_at timestamptz, batch_id text, value_date date,
  created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE UNIQUE INDEX instruction_by_provider_ref ON payment_instructions (rail, provider_ref);
CREATE INDEX instruction_by_source ON payment_instructions (source_id);
CREATE INDEX instruction_open ON payment_instructions (state, created_at) WHERE state IN ('SUBMITTED','ACCEPTED');

CREATE TABLE settlement_batches (
  rail text NOT NULL, batch_id text NOT NULL, value_date date NOT NULL,
  gross_minor bigint NOT NULL, fee_minor bigint NOT NULL, net_minor bigint NOT NULL,
  unexplained_minor bigint NOT NULL, lines int NOT NULL, matched_lines int NOT NULL,
  bank_account text, bank_ref text, imported_at timestamptz NOT NULL,
  PRIMARY KEY (rail, batch_id));
CREATE INDEX settlement_unbanked ON settlement_batches (value_date) WHERE bank_ref IS NULL;

CREATE TABLE settlement_lines (
  rail text NOT NULL, batch_id text NOT NULL, line int NOT NULL, provider_ref text NOT NULL,
  kind text NOT NULL, gross_minor bigint NOT NULL, fee_minor bigint NOT NULL, net_minor bigint NOT NULL,
  instruction_id uuid, match text NOT NULL CHECK (match IN ('MATCHED','AMOUNT_MISMATCH','UNKNOWN')),
  PRIMARY KEY (rail, batch_id, line));

CREATE TABLE bank_lines (
  account text NOT NULL, bank_ref text NOT NULL, value_date date NOT NULL, amount_minor bigint NOT NULL,
  reference text NOT NULL, rail text, batch_id text, imported_at timestamptz NOT NULL,
  PRIMARY KEY (account, bank_ref));

-- The last business day whose statement was read in full, per account.
CREATE TABLE bank_cursor (account text PRIMARY KEY, complete_through date NOT NULL);

CREATE TABLE ledger_expectations (
  external_ref text PRIMARY KEY, account text NOT NULL,
  debit_minor bigint NOT NULL, credit_minor bigint NOT NULL,
  rail text NOT NULL, subject_date date NOT NULL,
  created_at timestamptz NOT NULL, confirmed_at timestamptz);
CREATE INDEX ledger_unconfirmed ON ledger_expectations (created_at) WHERE confirmed_at IS NULL;

CREATE TABLE recon_breaks (
  id uuid PRIMARY KEY, kind text NOT NULL, rail text NOT NULL, subject text NOT NULL,
  amount_minor bigint NOT NULL, subject_date date NOT NULL, detected_at timestamptz NOT NULL,
  state text NOT NULL CHECK (state IN ('OPEN','RESOLVED')),
  resolution text CHECK (resolution IN ('MATCHED','ADJUSTED','NO_ACTION')),
  journal_ref text, note text, resolved_by text, resolved_at timestamptz,
  UNIQUE (kind, subject));
CREATE INDEX recon_breaks_open ON recon_breaks (detected_at) WHERE state = 'OPEN';

CREATE TABLE recon_runs (id boolean PRIMARY KEY DEFAULT true CHECK (id), last_run_at timestamptz NOT NULL);
