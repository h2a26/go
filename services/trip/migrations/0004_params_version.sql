-- The parameter set version (trip@/v3) behind the trip's last parameter-dependent
-- decision: a cancellation fee, a no-show or the billable waiting in the final fare
-- (ADR-0018). NULL for trips decided before the parameter store, and for trips with no
-- such decision.
ALTER TABLE trips ADD COLUMN params_version text;
