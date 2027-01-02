-- The outbox relay's leader deletes marks older than 30 days (conventions §4); rows arrive in
-- time order, so a block-range index finds them.
CREATE INDEX processed_events_at ON processed_events USING brin (processed_at);
