-- Payments slice E4a (TSD §5.15, PAY-BR-32): paying what is owed by FPX or DuitNow on the
-- provider's hosted page. A paid checkout is a COLLECTION instruction.
ALTER TABLE payment_instructions DROP CONSTRAINT payment_instructions_kind_check,
  ADD CONSTRAINT payment_instructions_kind_check CHECK (kind IN ('CAPTURE','MIT_CHARGE','REFUND','PAYOUT','COLLECTION'));
ALTER TABLE payment_instructions DROP CONSTRAINT payment_instructions_source_type_check,
  ADD CONSTRAINT payment_instructions_source_type_check CHECK (source_type IN ('CHARGE','REFUND','PAYOUT','CHECKOUT'));

CREATE TABLE checkouts (
  id uuid PRIMARY KEY,
  owner_type text NOT NULL CHECK (owner_type IN ('RIDER','DRIVER')),
  owner_id uuid NOT NULL,
  purpose text NOT NULL CHECK (purpose IN ('RIDER_OUTSTANDING','DRIVER_DEBT')),
  method text NOT NULL CHECK (method IN ('FPX','DUITNOW')),
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  psp text NOT NULL, psp_checkout text NOT NULL, url text NOT NULL,
  charge_id uuid REFERENCES charges,                 -- a rider's SETTLEMENT charge holding the items
  state text NOT NULL CHECK (state IN ('OPEN','PAID','FAILED','EXPIRED')),
  failure_code text, psp_ref text,
  request_id text NOT NULL UNIQUE,
  expires_at timestamptz NOT NULL, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE INDEX checkouts_open ON checkouts (expires_at) WHERE state = 'OPEN';
CREATE INDEX checkouts_owner ON checkouts (owner_id, created_at);
