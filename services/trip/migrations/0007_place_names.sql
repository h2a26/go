-- What the pickup and the drop-off are called, asked from maps at booking (trip TSD §5.9):
-- {"name","street","area"}. Personal data, kept as long as the points. NULL: not known, or booked
-- before this was kept.
ALTER TABLE trips ADD COLUMN pickup_place jsonb, ADD COLUMN dropoff_place jsonb;
