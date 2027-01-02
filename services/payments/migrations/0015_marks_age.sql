-- The outbox relay's leader deletes request marks older than 30 days (conventions §4); rows
-- arrive in time order, so a block-range index finds them.
CREATE INDEX idempotency_keys_at ON idempotency_keys USING brin (created_at);
