-- Refund vouchers (pricing TSD §3, §5.3; PAY-BR-18): a single-use grant on a future trip,
-- never a balance. A part use leaves a new voucher (parent_id) for the rest, with the same
-- refund and expiry.
CREATE TABLE vouchers (
  id uuid PRIMARY KEY,
  refund_id uuid NOT NULL,
  parent_id uuid REFERENCES vouchers,
  rider_id uuid NOT NULL,
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  expires_at timestamptz NOT NULL,
  state text NOT NULL CHECK (state IN ('ISSUED','RESERVED','CONSUMED','EXPIRED')),
  quote_id text, trip_id uuid, used_minor bigint,
  reserved_at timestamptz, settled_at timestamptz,
  created_at timestamptz NOT NULL);
CREATE UNIQUE INDEX vouchers_one_per_refund ON vouchers (refund_id) WHERE parent_id IS NULL;
CREATE UNIQUE INDEX vouchers_one_remainder ON vouchers (parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX vouchers_rider_open ON vouchers (rider_id, expires_at) WHERE state IN ('ISSUED','RESERVED');
CREATE INDEX vouchers_quote ON vouchers (quote_id) WHERE state = 'RESERVED';
CREATE INDEX vouchers_trip ON vouchers (trip_id) WHERE state = 'RESERVED';
CREATE INDEX vouchers_due ON vouchers (expires_at) WHERE state = 'ISSUED';
