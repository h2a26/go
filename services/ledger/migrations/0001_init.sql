-- Ledger schema (payments-ledger TSD §3.2). Locally the tables are not partitioned and the
-- insert-only rule is a trigger rather than DB grants; see the TSD's implementation status.

CREATE TABLE accounts (
  id uuid PRIMARY KEY, code text NOT NULL UNIQUE,
  kind text NOT NULL, owner_type text, owner_id uuid, currency char(3) NOT NULL DEFAULT 'MYR',
  normal_side char(1) NOT NULL CHECK (normal_side IN ('D','C')), balance_maintained boolean NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now());

CREATE TABLE journal_transactions (
  id uuid PRIMARY KEY, external_ref text NOT NULL, type text NOT NULL, template_version int NOT NULL,
  occurred_at timestamptz NOT NULL, posted_at timestamptz NOT NULL, metadata jsonb NOT NULL DEFAULT '{}');

CREATE TABLE journal_refs (external_ref text PRIMARY KEY, txn_id uuid NOT NULL);

CREATE TABLE ledger_entries (
  txn_id uuid NOT NULL REFERENCES journal_transactions (id), line smallint NOT NULL,
  account_id uuid NOT NULL REFERENCES accounts (id),
  direction char(1) NOT NULL CHECK (direction IN ('D','C')), amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  line_kind text NOT NULL, subject_id uuid,
  PRIMARY KEY (txn_id, line));
CREATE INDEX ledger_entries_account ON ledger_entries (account_id, txn_id);

-- Invariant 3: every transaction balances. Checked in Go before the insert and again here at
-- commit, so no code path can leave a one-sided posting.
CREATE FUNCTION ledger_check_balanced() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE d bigint; c bigint;
BEGIN
  SELECT coalesce(sum(amount_minor) FILTER (WHERE direction = 'D'), 0),
         coalesce(sum(amount_minor) FILTER (WHERE direction = 'C'), 0)
    INTO d, c FROM ledger_entries WHERE txn_id = NEW.txn_id;
  IF d <> c THEN
    RAISE EXCEPTION 'UNBALANCED_TRANSACTION %: debits % credits %', NEW.txn_id, d, c USING ERRCODE = '23514';
  END IF;
  RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER ledger_entries_balanced AFTER INSERT ON ledger_entries
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ledger_check_balanced();

-- Journals are insert-only: corrections are new journals, never edits.
CREATE FUNCTION ledger_insert_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION '% is insert-only', TG_TABLE_NAME USING ERRCODE = '42501'; END $$;
CREATE TRIGGER journal_transactions_insert_only BEFORE UPDATE OR DELETE ON journal_transactions
  FOR EACH ROW EXECUTE FUNCTION ledger_insert_only();
CREATE TRIGGER journal_refs_insert_only BEFORE UPDATE OR DELETE ON journal_refs
  FOR EACH ROW EXECUTE FUNCTION ledger_insert_only();
CREATE TRIGGER ledger_entries_insert_only BEFORE UPDATE OR DELETE ON ledger_entries
  FOR EACH ROW EXECUTE FUNCTION ledger_insert_only();

CREATE TABLE account_balances (
  account_id uuid PRIMARY KEY REFERENCES accounts (id), balance_minor bigint NOT NULL, version bigint NOT NULL);

-- Open items per trip on rider_receivable. A capture may arrive before its completion
-- journal (different topics), so open_minor may be negative for a while.
CREATE TABLE receivable_items (
  trip_id uuid PRIMARY KEY, rider_id uuid NOT NULL, original_minor bigint NOT NULL, open_minor bigint NOT NULL,
  opened_at timestamptz NOT NULL, closed_at timestamptz);
CREATE INDEX receivable_open ON receivable_items (opened_at) WHERE open_minor <> 0;

-- Earnings read model (PAY-FR-06); CASH_COLLECTED is a memo row outside the net.
CREATE TABLE driver_earnings_daily (
  driver_id uuid NOT NULL, business_date date NOT NULL, line_kind text NOT NULL, amount_minor bigint NOT NULL,
  trips int NOT NULL, PRIMARY KEY (driver_id, business_date, line_kind));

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
