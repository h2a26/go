-- Slice T2 (TSD §5.7, §13.4): evidence copied into cases, the retention purge and legal holds.
ALTER TABLE cases ADD COLUMN purge_after timestamptz, ADD COLUMN purged_at timestamptz;
CREATE INDEX cases_purge_due ON cases (purge_after) WHERE purged_at IS NULL AND purge_after IS NOT NULL;

-- One capture per case and phase, retried until done (ts-evidence).
CREATE TABLE evidence_tasks (
  case_id    uuid NOT NULL REFERENCES cases (id),
  phase      text NOT NULL CHECK (phase IN ('OPEN', 'TRIP_END')),
  final_seq  bigint NOT NULL DEFAULT 0,   -- TRIP_END: the trace's last point (TripCompleted.final_seq)
  due_at     timestamptz NOT NULL,
  attempts   int NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (case_id, phase));
CREATE INDEX evidence_tasks_due ON evidence_tasks (due_at);

CREATE TABLE case_evidence (
  case_id     uuid NOT NULL REFERENCES cases (id),
  seq         int NOT NULL,
  source      text NOT NULL CHECK (source IN ('TRIP', 'TRACE', 'CHAT', 'CALLS', 'REPORT', 'PHOTO')),
  phase       text NOT NULL,
  object_key  text NOT NULL,
  sha256      bytea NOT NULL,
  size_bytes  bigint NOT NULL,
  captured_at timestamptz NOT NULL,
  PRIMARY KEY (case_id, seq),
  UNIQUE (case_id, phase, source));

-- Local stand-in for the S3 bucket under the trust-safety KMS key (the EvidenceStore port).
CREATE TABLE evidence_objects (object_key text PRIMARY KEY, content bytea NOT NULL);

CREATE TABLE legal_holds (
  id            uuid PRIMARY KEY,
  case_id       uuid NOT NULL REFERENCES cases (id),
  reason        text NOT NULL,
  authority_ref text,
  placed_by     text NOT NULL,
  placed_at     timestamptz NOT NULL,
  review_by     timestamptz NOT NULL,    -- placed_at + SAF-P-08, renewed on review
  lifted_by     text,
  lifted_at     timestamptz);
CREATE INDEX legal_holds_active ON legal_holds (case_id) WHERE lifted_at IS NULL;
CREATE INDEX legal_holds_review ON legal_holds (review_by) WHERE lifted_at IS NULL;
