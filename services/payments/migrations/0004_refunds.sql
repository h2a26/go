-- Refunds (payments-ledger TSD §3.1, §5.9; PAY-BR-14..19). One open refund per trip; the
-- reason comes from the catalog PAY-P-14 and the destination from PAY-P-12, both recorded
-- with the parameter version they were decided by.
CREATE TABLE refunds (
  id uuid PRIMARY KEY,
  trip_id uuid NOT NULL, rider_id uuid NOT NULL, driver_id uuid,
  city text NOT NULL,
  payment_method text NOT NULL,                 -- CASH, or the method id the trip was paid with
  method_kind text NOT NULL,                    -- CASH | CARD | EWALLET (PAY-P-12 key)
  charge_id uuid REFERENCES charges,            -- the charge refunded (ORIGINAL_METHOD)
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  commission_minor bigint NOT NULL DEFAULT 0,   -- commission on the refunded part (DRIVER liable)
  reason_code text NOT NULL,
  liable_party text NOT NULL,                   -- DRIVER | PLATFORM | GOODWILL
  destination text,                             -- ORIGINAL_METHOD | VOUCHER | BANK_TRANSFER; set at approval
  state text NOT NULL,                          -- REQUESTED | IN_REVIEW | APPROVED | PAID | REJECTED
  review jsonb,                                 -- fare-review inputs and results, evidence refs
  requested_by text NOT NULL,                   -- RIDER | STAFF
  requester_id text NOT NULL,                   -- the rider or the staff member
  reviewer_id text, note text, review_note text,
  psp text, psp_ref text,
  request_id text NOT NULL UNIQUE,
  params_version text NOT NULL,
  version int NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE UNIQUE INDEX one_open_refund_per_trip ON refunds (trip_id) WHERE state IN ('REQUESTED','IN_REVIEW','APPROVED');
CREATE INDEX refunds_trip ON refunds (trip_id);
CREATE INDEX refunds_queue ON refunds (created_at) WHERE state IN ('REQUESTED','IN_REVIEW');

-- refunded_minor (0001) is what refunds gave back of a capture: never more than taken (PAY-BR-06).
ALTER TABLE charges ADD CONSTRAINT refunded_within_captured CHECK (refunded_minor >= 0 AND refunded_minor <= captured_minor);
