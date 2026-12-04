-- What a driver's offer shows besides the pickup (dispatch FSD §4), copied from the quote
-- at booking so a re-dispatch after a driver cancel offers the same terms.
ALTER TABLE trips
  ADD COLUMN est_driver_net_minor bigint NOT NULL DEFAULT 0,
  ADD COLUMN route_distance_m int NOT NULL DEFAULT 0,
  ADD COLUMN route_duration_s int NOT NULL DEFAULT 0,
  ADD COLUMN surge_x10 int NOT NULL DEFAULT 10;
