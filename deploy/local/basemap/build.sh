#!/bin/sh
# Builds the map the apps draw (ADR-0022 D1, D2) from the same OSM extract as Valhalla's tiles: `make maps-basemap`.
# Output in data/maps/basemap, served by the `basemap` container on :8090:
#   www/malaysia-<build>.pmtiles  one file of vector tiles, read by byte ranges; a new name for every build
#   www/malaysia.json             says which file is current; the apps ask for this one
#   www/fonts/                    Noto Sans glyphs for the labels (OFL)
# Downloads about 2.5 GB once into data/maps/basemap/sources: coastlines, Natural Earth, land cover, place ranking.
set -eu
cd "$(dirname "$0")/../../.."

BASEMAPS=42ffaaa4a85a41bfcb23e43cc0f5b492a5eca123 # protomaps/basemaps, 2026-09-11
FONTS=028c18f713baecad011301ff7a69acc39bcc2ae7    # protomaps/basemaps-assets, 2025-10-31
IMAGE=rh-local/basemap:42ffaaa
OUT=data/maps/basemap
SRC=$OUT/sources

[ -f data/maps/malaysia.osm.pbf ] || { echo "no OSM extract: run make maps-tiles first" >&2; exit 1; }
mkdir -p "$SRC" "$OUT/www"

fetch() { # file, URL: resumes a broken download, keeps a finished one
	[ -f "$1" ] && return
	echo "downloading $2"
	curl -fL --retry 5 --retry-all-errors -C - -o "$1.part" "$2"
	mv "$1.part" "$1"
}
fetch $SRC/water-polygons-split-3857.zip https://osmdata.openstreetmap.de/download/water-polygons-split-3857.zip
fetch $SRC/land-polygons-split-3857.zip https://osmdata.openstreetmap.de/download/land-polygons-split-3857.zip
fetch $SRC/natural_earth_vector.gpkg.zip https://naciscdn.org/naturalearth/packages/natural_earth_vector.gpkg.zip
fetch $SRC/daylight-landcover.gpkg https://r2-public.protomaps.com/datasets/daylight-landcover.gpkg
fetch $SRC/qrank.csv.gz https://qrank.toolforge.org/download/qrank.csv.gz
fetch $SRC/pgf-encoding.zip https://wipfli.github.io/pgf-encoding/pgf-encoding.zip

if [ ! -d "$OUT/www/fonts" ]; then
	fetch $OUT/fonts.tgz "https://codeload.github.com/protomaps/basemaps-assets/tar.gz/$FONTS"
	mkdir -p "$OUT/fonts.tmp"
	tar -xzf "$OUT/fonts.tgz" -C "$OUT/fonts.tmp" --strip-components=2 "basemaps-assets-$FONTS/fonts"
	mv "$OUT/fonts.tmp" "$OUT/www/fonts"
	rm "$OUT/fonts.tgz"
fi

docker image inspect "$IMAGE" >/dev/null 2>&1 ||
	docker build -t "$IMAGE" "https://github.com/protomaps/basemaps.git#$BASEMAPS:tiles"

ln -f data/maps/malaysia.osm.pbf "$SRC/malaysia.osm.pbf" # the same file, not a copy

# The extract refers to a few points as far as India and Japan; without bounds the map covers the sea between them.
BOUNDS=99.4,0.8,119.5,7.6 # west, south, east, north of Malaysia

docker run --rm -e JAVA_TOOL_OPTIONS="-Xmx${HEAP:-3g}" \
	-v "$PWD/$OUT:/tiles/data" \
	"$IMAGE" --area=malaysia --bounds=$BOUNDS --output=data/next.pmtiles --tmpdir=/tmp/planetiler --storage=mmap --force

# A phone keeps the index of a file it has read. Were a new map put under the old name, that index would point at the
# wrong bytes and the map would stay blank, so the name changes and malaysia.json follows. nginx fills in HOST.
NEW=malaysia-$(date -u +%Y%m%d%H%M%S).pmtiles
mv "$OUT/next.pmtiles" "$OUT/www/$NEW"
cat > "$OUT/www/next.json" <<EOF
{"tilejson":"3.0.0","scheme":"xyz","tiles":["pmtiles://http://HOST/$NEW"],"minzoom":0,"maxzoom":15,"bounds":[$BOUNDS]}
EOF
mv "$OUT/www/next.json" "$OUT/www/malaysia.json"
find "$OUT/www" -name 'malaysia*.pmtiles' ! -name "$NEW" -delete
ls -l "$OUT/www/$NEW"
