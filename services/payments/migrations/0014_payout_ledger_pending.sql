-- A driver whose last payout the ledger has not posted yet is skipped (TSD §5.14): the
-- balance still holds the money that is on its way out.
ALTER TABLE payouts DROP CONSTRAINT payouts_skip_reason_check;
ALTER TABLE payouts ADD CONSTRAINT payouts_skip_reason_check
  CHECK (skip_reason IN ('BELOW_MINIMUM','NO_ACCOUNT','COOL_OFF','HOLD','LEDGER_PENDING'));
