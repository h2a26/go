-- trust-safety TSD §13.12: a setup trust-safety stepped up must pass 3-D Secure (SAF-BR-06).
ALTER TABLE setup_sessions ADD COLUMN step_up boolean NOT NULL DEFAULT false;
