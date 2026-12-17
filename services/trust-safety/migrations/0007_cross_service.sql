-- Slice T5b (TSD §13.12): card testing, refund requests and sign-ups.
-- A rider-only FRAUD case (no driver) is open once too: the index treats a missing driver
-- like a missing rider.
DROP INDEX one_open_fraud_per_signal;
CREATE UNIQUE INDEX one_open_fraud_per_signal
  ON cases (coalesce(subject_driver_id, '00000000-0000-0000-0000-000000000000'::uuid),
            coalesce(subject_rider_id, '00000000-0000-0000-0000-000000000000'::uuid), signal)
  WHERE kind = 'FRAUD' AND signal IS NOT NULL AND state <> 'RESOLVED';

-- Every CheckRisk call for ADD_CARD (per rider and per device) and REFUND (per rider); 90 days.
CREATE TABLE risk_attempts (
  context  text NOT NULL CHECK (context IN ('ADD_CARD', 'REFUND')),
  key_type text NOT NULL CHECK (key_type IN ('RIDER', 'DEVICE')),
  key      text NOT NULL,
  at       timestamptz NOT NULL);
CREATE INDEX risk_attempts_key ON risk_attempts (context, key_type, key, at);

-- New rider accounts (SAF-BR-05); 90 days.
CREATE TABLE signups (
  user_id     uuid PRIMARY KEY,
  device_id   text NOT NULL,
  phone_range text NOT NULL,
  at          timestamptz NOT NULL);
CREATE INDEX signups_device ON signups (device_id, at);
CREATE INDEX signups_range ON signups (phone_range, at);
