-- What the final fare was computed from (trip TSD §3, §5.3), so a refund's fare review can
-- replay it exactly (NFR §3 invariant 5). NULL source: finalised before these were kept.
ALTER TABLE trips ADD COLUMN fare_actuals bytea, ADD COLUMN fare_waiting_s int, ADD COLUMN fare_source text;
