-- The parameter set version (payments@/v3) behind each decision (ADR-0018): a charge's
-- hold or retry schedule, and the debt limits a driver's status was judged by. NULL for
-- rows decided before the parameter store.
ALTER TABLE charges ADD COLUMN params_version text;
ALTER TABLE driver_debt_status ADD COLUMN params_version text;
