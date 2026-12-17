-- Slice T3 (TSD §5.3, §13.6): ride check.
-- Trips under ride check, so an instance that is handed a partition can load the drivers
-- already on a trip (the topic only delivers starts and ends from its committed offset).
CREATE TABLE ride_trips (
  driver_id  uuid PRIMARY KEY,
  trip_id    uuid NOT NULL UNIQUE,
  rider_id   uuid NOT NULL,
  polyline   text NOT NULL DEFAULT '',
  started_at timestamptz NOT NULL);

CREATE TABLE ride_checks (
  id                uuid PRIMARY KEY,
  trip_id           uuid NOT NULL,
  kind              text NOT NULL CHECK (kind IN ('LONG_STOP', 'ROUTE_DEVIATION')),
  rider_id          uuid NOT NULL,
  driver_id         uuid NOT NULL,
  detected_at       timestamptz NOT NULL,
  answer_by         timestamptz NOT NULL,
  rider_answer      text,
  driver_answer     text,
  escalated_case_id uuid REFERENCES cases (id),
  closed_at         timestamptz);   -- an answer of OK or an escalation closes it
CREATE INDEX ride_checks_recent ON ride_checks (trip_id, kind, detected_at);
CREATE INDEX ride_checks_due ON ride_checks (answer_by) WHERE closed_at IS NULL;
