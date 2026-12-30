-- Photos of papers (TSD §5.8), appeals and refusals (§5.9), and the lesson's version (§5.10).

-- A row is an upload until document_id is set; unused rows are deleted after DRV-P-12.
CREATE TABLE document_photos (
  id          uuid PRIMARY KEY,
  driver_id   uuid NOT NULL REFERENCES drivers,
  kind        text NOT NULL,
  vehicle_id  uuid REFERENCES vehicles,
  page        text NOT NULL CHECK (page IN ('FRONT', 'BACK', 'LEFT', 'RIGHT', 'INSIDE')),
  object_key  text NOT NULL UNIQUE,                   -- random; never logged
  size_bytes  int NOT NULL CHECK (size_bytes > 0),
  sha256      bytea NOT NULL CHECK (length(sha256) = 32),
  document_id uuid REFERENCES documents,
  created_at  timestamptz NOT NULL,
  UNIQUE (document_id, page));
CREATE INDEX document_photos_unused ON document_photos (created_at) WHERE document_id IS NULL;

ALTER TABLE documents DROP COLUMN s3_key;             -- never used: a paper has one or more photos

ALTER TABLE driver_actions DROP CONSTRAINT driver_actions_action_check;
ALTER TABLE driver_actions ADD CONSTRAINT driver_actions_action_check
  CHECK (action IN ('SUSPEND', 'REACTIVATE', 'DEACTIVATE', 'REJECT'));

-- The table existed since 0001 and nothing wrote to it.
DROP TABLE appeals;
CREATE TABLE appeals (
  id            uuid PRIMARY KEY,
  action_id     uuid NOT NULL UNIQUE REFERENCES driver_actions,   -- one appeal per action (DRV-BR-13)
  driver_id     uuid NOT NULL REFERENCES drivers,
  text_enc      bytea,                                -- the driver's words, field-encrypted
  state         text NOT NULL CHECK (state IN ('OPEN', 'UPHELD', 'REFUSED')),
  decided_by    text,
  decision_note text,
  decided_at    timestamptz,
  created_at    timestamptz NOT NULL);
CREATE INDEX appeals_open ON appeals (created_at) WHERE state = 'OPEN';
CREATE INDEX appeals_driver ON appeals (driver_id);

ALTER TABLE drivers
  ADD COLUMN training_version text NOT NULL DEFAULT '',
  -- When the driver first became ACTIVE: what an upheld appeal goes back to depends on it.
  ADD COLUMN activated_at timestamptz;
UPDATE drivers SET activated_at = updated_at
  WHERE status IN ('ACTIVE', 'SUSPENDED') OR id IN (SELECT driver_id FROM online_sessions);
