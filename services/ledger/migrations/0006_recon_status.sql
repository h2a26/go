-- Slice E2 (payments-ledger TSD §5.13, PAY-BR-26): the open reconciliation breaks payments
-- last reported, per business date, which month close checks. Replaced on each report.

CREATE TABLE recon_status (
  day date PRIMARY KEY,
  open_breaks int NOT NULL CHECK (open_breaks > 0),
  open_minor bigint NOT NULL CHECK (open_minor >= 0));

CREATE TABLE recon_reported (
  id boolean PRIMARY KEY DEFAULT true CHECK (id),
  reported_at timestamptz NOT NULL);
