-- The parameter set version (driver-supply@/v3) behind each decision (ADR-0018): the
-- eligibility and liveness rules that let an online session start, and the appeal window
-- of a suspension or deactivation. NULL for rows decided before the parameter store.
ALTER TABLE online_sessions ADD COLUMN params_version text;
ALTER TABLE driver_actions ADD COLUMN params_version text;
