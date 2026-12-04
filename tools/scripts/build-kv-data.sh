#!/usr/bin/env bash
# Builds the Klang Valley road graph and place layer for fleetsim and the POI file for
# routebench/matchbench from the Geofabrik extract. Run in CI or on a workstation with
# osmium-tool installed; outputs are too large to keep in the repository.
#
#   tools/scripts/build-kv-data.sh [out_dir]
#
# Outputs in out_dir (default data/kv):
#   roads.geojson   drivable roads for `fleetsim run -graph`
#   places.csv      weighted places for demand layers and `routebench gen -pois`
set -euo pipefail

out="${1:-data/kv}"
extract_url="https://download.geofabrik.de/asia/malaysia-singapore-brunei-latest.osm.pbf"
bbox="101.3,2.7,101.95,3.35"   # Klang Valley including KLIA and Putrajaya

command -v osmium >/dev/null || { echo "osmium-tool is required" >&2; exit 1; }
mkdir -p "$out"
pbf="$out/msb.osm.pbf"
if [[ ! -f "$pbf" ]]; then
  echo "downloading $extract_url (about 300 MB)" >&2
  curl -fsSL -o "$pbf.tmp" "$extract_url"
  mv "$pbf.tmp" "$pbf"
fi

osmium extract --overwrite -b "$bbox" "$pbf" -o "$out/kv.osm.pbf"

# Roads: only the classes fleetsim drives on.
osmium tags-filter --overwrite "$out/kv.osm.pbf" \
  w/highway=motorway,motorway_link,trunk,trunk_link,primary,primary_link,secondary,secondary_link,tertiary,tertiary_link,unclassified,residential,living_street,service \
  -o "$out/roads.osm.pbf"
osmium export --overwrite "$out/roads.osm.pbf" --geometry-types=linestring -o "$out/roads.geojson"

# Places: stations, malls, hospitals, campuses, hotels, offices, airport terminals.
osmium tags-filter --overwrite "$out/kv.osm.pbf" \
  nwr/railway=station nwr/public_transport=station nwr/shop=mall nwr/amenity=hospital,university,college \
  nwr/tourism=hotel nwr/office nwr/building=office nwr/aeroway=terminal \
  -o "$out/places.osm.pbf"
osmium export --overwrite "$out/places.osm.pbf" --geometry-types=point,polygon -o "$out/places.geojson"
go run ./tools/fleetsim pois -in "$out/places.geojson" -out "$out/places.csv"

echo "wrote $out/roads.geojson and $out/places.csv" >&2
