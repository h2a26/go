-- Slice E3a (TSD §5.14, PAY-BR-27): payout accounts of drivers and riders. The account
-- number and the holder name are field-encrypted; the blind index finds the same account
-- again without decrypting. An owner has at most one current account (ACTIVE, or INVALID
-- after a failed or returned payout until they add another).

CREATE TABLE bank_accounts (
  id uuid PRIMARY KEY,
  owner_type text NOT NULL CHECK (owner_type IN ('DRIVER','RIDER')),
  owner_id uuid NOT NULL,
  bank_code text NOT NULL,
  account_enc bytea NOT NULL,
  account_bidx bytea NOT NULL,
  last4 text NOT NULL,
  holder_enc bytea NOT NULL,
  state text NOT NULL CHECK (state IN ('ACTIVE','REPLACED','INVALID')),
  cool_off_until timestamptz NOT NULL,
  invalid_reason text,
  added_at timestamptz NOT NULL,
  ended_at timestamptz);
CREATE UNIQUE INDEX bank_accounts_current ON bank_accounts (owner_type, owner_id) WHERE state IN ('ACTIVE','INVALID');
CREATE INDEX bank_accounts_by_owner ON bank_accounts (owner_type, owner_id, added_at DESC);
