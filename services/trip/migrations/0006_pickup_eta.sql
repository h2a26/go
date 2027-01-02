-- The pickup time of the offer the driver accepted: with the assignment it is the arrival the rider
-- was promised, and a cancel is free when the driver is far behind it (TRP-BR-04, trip TSD §5.4).
-- NULL: no driver, or assigned before this was kept.
ALTER TABLE trips ADD COLUMN pickup_eta_s int;
