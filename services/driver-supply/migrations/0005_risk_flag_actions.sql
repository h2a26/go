-- trust-safety's RiskFlagged applied here (driver-supply TSD §4, trust-safety TSD §13.2): the
-- suspension a flag caused, so clearing the flag resolves exactly that suspension.
ALTER TABLE risk_flags_local ADD COLUMN action_id uuid, ADD COLUMN case_id uuid;
