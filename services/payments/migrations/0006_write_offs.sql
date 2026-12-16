-- Write-offs (payments-ledger TSD §5.10, PAY-BR-17): an item written off in the accounts is
-- still owed and still blocks; written_off_at tells a later payment it is a recovery.
ALTER TABLE rider_outstanding ADD COLUMN written_off_at timestamptz;
DROP INDEX rider_outstanding_open;
CREATE INDEX rider_outstanding_open ON rider_outstanding (rider_id) WHERE state IN ('OPEN','COLLECTING','WRITTEN_OFF');
CREATE INDEX rider_outstanding_write_off_due ON rider_outstanding (opened_at) WHERE state = 'OPEN' AND kind = 'FAILED_CHARGE';
