#!/bin/sh
# Builds Valhalla routing tiles for the local stack (maps TSD §5.2, local form): run by
# `make maps-tiles` inside the pinned Valhalla image with data/maps mounted at /data.
# Input: /data/malaysia.osm.pbf. Output: /data/valhalla.json, /data/tiles.tar (served),
# /data/admins.sqlite. No timezone database and no historical speeds: maps sends no
# depart-at time, so routes use Valhalla's default speeds (stage 0, ADR-0002 D4).
set -eu
cd /data
rm -rf tiles tiles.tar admins.sqlite
valhalla_build_config \
  --mjolnir-tile-dir /data/tiles \
  --mjolnir-tile-extract /data/tiles.tar \
  --mjolnir-admin /data/admins.sqlite \
  --mjolnir-timezone /data/timezones.sqlite \
  --mjolnir-concurrency "${CONCURRENCY:-6}" \
  --httpd-service-listen 'tcp://*:8002' \
  > valhalla.json
valhalla_build_admins -c valhalla.json malaysia.osm.pbf
valhalla_build_tiles -c valhalla.json malaysia.osm.pbf
valhalla_build_extract -c valhalla.json -v
rm -rf tiles
echo "tiles built: $(ls -l tiles.tar)"
