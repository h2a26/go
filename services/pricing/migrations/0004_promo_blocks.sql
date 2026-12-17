-- trust-safety's BLOCK_PROMO flags on riders (SAF-BR-05, trust-safety TSD §13.12).
CREATE TABLE promo_blocks (
  flag_id    uuid PRIMARY KEY,
  rider_id   uuid NOT NULL,
  created_at timestamptz NOT NULL);
CREATE INDEX promo_blocks_rider ON promo_blocks (rider_id);
