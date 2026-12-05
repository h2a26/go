-- Threat model TM-31 (hardening round 1, H5): the journal is append-only by grants as
-- well as by row triggers. The service's own role keeps INSERT and SELECT only, and a
-- statement trigger refuses TRUNCATE, which row triggers do not see. A table owner could
-- grant the privileges back; in AWS the tables are owned by the migration role, not the
-- service's (ADR-0019 CD), so the grant cannot be undone at run time.
REVOKE UPDATE, DELETE, TRUNCATE ON journal_transactions, journal_refs, ledger_entries FROM CURRENT_USER;

CREATE TRIGGER journal_transactions_no_truncate BEFORE TRUNCATE ON journal_transactions
  FOR EACH STATEMENT EXECUTE FUNCTION ledger_insert_only();
CREATE TRIGGER journal_refs_no_truncate BEFORE TRUNCATE ON journal_refs
  FOR EACH STATEMENT EXECUTE FUNCTION ledger_insert_only();
CREATE TRIGGER ledger_entries_no_truncate BEFORE TRUNCATE ON ledger_entries
  FOR EACH STATEMENT EXECUTE FUNCTION ledger_insert_only();
