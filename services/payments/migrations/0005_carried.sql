-- Carried fees (payments-ledger TSD §5.4, PAY-BR-13): the trip that is collecting an item.
ALTER TABLE rider_outstanding ADD COLUMN collecting_trip_id uuid;
CREATE INDEX rider_outstanding_collecting_trip ON rider_outstanding (collecting_trip_id) WHERE state = 'COLLECTING';
