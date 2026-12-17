-- Slice T5a (TSD §13.10): fraud signals on inputs trust-safety already receives.
-- A FRAUD case's signal; one open case per driver, rider and signal.
ALTER TABLE cases ADD COLUMN signal text;
CREATE UNIQUE INDEX one_open_fraud_per_signal
  ON cases (subject_driver_id, coalesce(subject_rider_id, '00000000-0000-0000-0000-000000000000'::uuid), signal)
  WHERE kind = 'FRAUD' AND signal IS NOT NULL AND state <> 'RESOLVED';

-- SAF-BR-07: trips that count against the driver; IDs and times only, kept 90 days.
CREATE TABLE trip_signals (
  trip_id   uuid NOT NULL,
  kind      text NOT NULL CHECK (kind IN ('ROUTE_DEVIATION', 'FAR_END')),
  driver_id uuid NOT NULL,
  at        timestamptz NOT NULL,
  PRIMARY KEY (trip_id, kind));
CREATE INDEX trip_signals_driver ON trip_signals (driver_id, at);

-- Threat model TM-10: a rider's cancels after assignment, per driver; kept 90 days.
CREATE TABLE pair_cancels (
  trip_id   uuid PRIMARY KEY,
  rider_id  uuid NOT NULL,
  driver_id uuid NOT NULL,
  at        timestamptz NOT NULL);
CREATE INDEX pair_cancels_pair ON pair_cancels (rider_id, driver_id, at);
