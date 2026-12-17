-- The simulated rails' own records (ADR-0021 D3), local only: what the stand-in PSP took
-- and gave back, the settlement batches it cut, and the stand-in bank's account lines.
-- They play the vendors' side; payments reads them only through the rails ports.

CREATE TABLE sim_psp_operations (
  rail text NOT NULL, ref text NOT NULL,
  kind text NOT NULL CHECK (kind IN ('PAYMENT','REFUND')),
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  at timestamptz NOT NULL,
  batch_id text,
  PRIMARY KEY (rail, ref));
CREATE INDEX sim_psp_unbatched ON sim_psp_operations (rail, at) WHERE batch_id IS NULL;

CREATE TABLE sim_psp_batches (
  rail text NOT NULL, batch_id text NOT NULL, value_date date NOT NULL, cut_at timestamptz NOT NULL,
  PRIMARY KEY (rail, batch_id));

CREATE TABLE sim_psp_batch_lines (
  rail text NOT NULL, batch_id text NOT NULL, line int NOT NULL, ref text NOT NULL, kind text NOT NULL,
  gross_minor bigint NOT NULL, fee_minor bigint NOT NULL, net_minor bigint NOT NULL,
  PRIMARY KEY (rail, batch_id, line));

CREATE TABLE sim_bank_lines (
  account text NOT NULL, bank_ref text NOT NULL, value_date date NOT NULL,
  amount_minor bigint NOT NULL CHECK (amount_minor <> 0), reference text NOT NULL, created_at timestamptz NOT NULL,
  PRIMARY KEY (account, bank_ref));
CREATE INDEX sim_bank_by_day ON sim_bank_lines (account, value_date);
