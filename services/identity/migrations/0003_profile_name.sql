-- The name is P1 data and field-encrypted like the phone number (identity TSD §5.9, threat model §2).
-- Nothing has written this table yet, so no name is lost.
ALTER TABLE profiles DROP COLUMN name, ADD COLUMN name_enc bytea;
