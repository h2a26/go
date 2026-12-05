-- 0002 revoked UPDATE on the journal tables, but PostgreSQL checks a foreign key with
-- SELECT ... FOR KEY SHARE on the referenced row, run as the table owner, and a row lock
-- needs UPDATE on at least one column. Without it every ledger_entries insert fails with
-- "permission denied for table journal_transactions". The role gets UPDATE on the key
-- column only; ledger_insert_only still refuses every UPDATE, so nothing can change.
GRANT UPDATE (id) ON journal_transactions TO CURRENT_USER;
