-- The names of the districts of pickup and drop-off, for the offer (DSP-FR-04, trip TSD §5.9).
ALTER TABLE jobs ADD COLUMN pickup_area_name text NOT NULL DEFAULT '', ADD COLUMN dropoff_area_name text NOT NULL DEFAULT '';
