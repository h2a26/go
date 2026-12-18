-- Payments slice E3c (TSD §5.14, PAY-BR-31): a refund paid by bank transfer on the payout
-- rail. A refund is sent to a bank account at most once; a transfer that fails or comes
-- back becomes a voucher, never lost.
CREATE TABLE refund_transfers (
  refund_id uuid PRIMARY KEY REFERENCES refunds,
  rider_id uuid NOT NULL,
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  instruction_id uuid NOT NULL REFERENCES payment_instructions,
  bank_account_id uuid REFERENCES bank_accounts,
  -- CONVERTED: the rider turned their voucher into this transfer.
  origin text NOT NULL CHECK (origin IN ('AGENT','CONVERTED')),
  state text NOT NULL CHECK (state IN ('CREATED','SUBMITTED','PAID','REDIRECTED')),
  failure_reason text,
  fee_minor bigint, value_date date,
  created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE INDEX refund_transfers_instruction ON refund_transfers (instruction_id);
