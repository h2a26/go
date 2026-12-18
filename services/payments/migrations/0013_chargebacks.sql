-- Payments slice E4b (TSD §5.15, PAY-BR-33, 34): chargebacks read from the provider's
-- dispute feed. The debit and any reversal are instructions, settled like any other.
ALTER TABLE payment_instructions DROP CONSTRAINT payment_instructions_kind_check,
  ADD CONSTRAINT payment_instructions_kind_check
  CHECK (kind IN ('CAPTURE','MIT_CHARGE','REFUND','PAYOUT','COLLECTION','CHARGEBACK','CHARGEBACK_REVERSAL'));
ALTER TABLE payment_instructions DROP CONSTRAINT payment_instructions_source_type_check,
  ADD CONSTRAINT payment_instructions_source_type_check
  CHECK (source_type IN ('CHARGE','REFUND','PAYOUT','CHECKOUT','CHARGEBACK'));

-- Why a card was removed: empty when the rider removed it, CHARGEBACK when a lost dispute did.
ALTER TABLE payment_methods ADD COLUMN removed_reason text;

CREATE TABLE chargebacks (
  id uuid PRIMARY KEY,
  psp text NOT NULL, case_id text NOT NULL,
  payment_ref text NOT NULL,
  charge_id uuid, trip_id uuid, rider_id uuid, method_id uuid,
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  fee_minor bigint NOT NULL CHECK (fee_minor >= 0),
  reason text NOT NULL,
  state text NOT NULL CHECK (state IN ('OPEN','SUBMITTED','ACCEPTED','WON','LOST')),
  due_at timestamptz NOT NULL,
  answered_by text,               -- SYSTEM or a staff ID
  evidence jsonb NOT NULL,        -- PAY-BR-34; never raw locations
  opened_at timestamptz NOT NULL, answered_at timestamptz, closed_at timestamptz,
  UNIQUE (psp, case_id));
CREATE INDEX chargebacks_open ON chargebacks (due_at) WHERE state = 'OPEN';
CREATE INDEX chargebacks_recent ON chargebacks (opened_at DESC);

-- How far each provider's dispute feed has been applied.
CREATE TABLE dispute_cursor (psp text PRIMARY KEY, seq bigint NOT NULL);
