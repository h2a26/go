-- Slice T4 (TSD §13.8): safety reports, lost items, blocks and the disclosure log.
-- One report per person per trip (SAF-BR-14); later text goes to the same case.
CREATE TABLE reports (
  trip_id     uuid NOT NULL,
  reporter_id uuid NOT NULL,
  role        text NOT NULL CHECK (role IN ('RIDER', 'DRIVER')),
  category    text NOT NULL,
  case_id     uuid NOT NULL REFERENCES cases (id),
  created_at  timestamptz NOT NULL,
  PRIMARY KEY (trip_id, reporter_id));

CREATE UNIQUE INDEX one_open_lost_item_per_trip ON cases (trip_id) WHERE kind = 'LOST_ITEM' AND state <> 'RESOLVED';
-- SAF-BR-15: a driver's lost items not returned, counted over SAF-P-10's window.
CREATE INDEX cases_lost_by_driver ON cases (subject_driver_id, resolved_at)
  WHERE kind = 'LOST_ITEM' AND resolution_code = 'NOT_RETURNED';
CREATE UNIQUE INDEX one_open_quality_review_per_driver ON cases (subject_driver_id)
  WHERE kind = 'QUALITY_REVIEW' AND state <> 'RESOLVED';

-- Mutual blocks (DSP-BR-06, SAF-FR-08); permanent.
CREATE TABLE blocks (
  rider_id   uuid NOT NULL,
  driver_id  uuid NOT NULL,
  source     text NOT NULL CHECK (source IN ('RIDER', 'SAFETY', 'LOW_RATING')),
  case_id    uuid,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (rider_id, driver_id));

-- SAF-BR-11: the disclosure log, kept apart from case retention.
CREATE TABLE data_requests (
  id           uuid PRIMARY KEY,
  authority    text NOT NULL,
  reference    text NOT NULL,
  scope        text NOT NULL,
  case_id      uuid,
  note         text NOT NULL DEFAULT '',
  approved_by  text NOT NULL,
  created_at   timestamptz NOT NULL,
  disclosed_at timestamptz);
