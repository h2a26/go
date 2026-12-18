-- Payments slice E3c (payments TSD §5.14, PAY-BR-31): a rider may turn an unused refund
-- voucher into a bank transfer, which cancels the voucher.
ALTER TABLE vouchers DROP CONSTRAINT vouchers_state_check,
  ADD CONSTRAINT vouchers_state_check CHECK (state IN ('ISSUED','RESERVED','CONSUMED','EXPIRED','CANCELLED'));
-- A transfer that fails after the conversion becomes a new voucher for the same refund.
DROP INDEX vouchers_one_per_refund;
CREATE UNIQUE INDEX vouchers_one_per_refund ON vouchers (refund_id) WHERE parent_id IS NULL AND state <> 'CANCELLED';
