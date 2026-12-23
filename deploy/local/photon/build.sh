#!/bin/sh
# Builds the place search index (ADR-0022 D1, D3) from the same OSM extract as the routes and the map:
# `make maps-search`. Nominatim, in a container that is thrown away, works out names and addresses; Photon turns
# them into its index with Malay, English and Chinese names, which the ready-made downloads do not have.
# Output in data/maps/photon/photon_data, served by the `photon` container on :2322.
set -eu
cd "$(dirname "$0")/../../.."

PHOTON=1.3.0
PHOTON_SHA=a89707c0045e4807b2a1180e132e68e108d998709f48b6c94b98a6e281f571a5
NOMINATIM=mediagis/nominatim:5.3.3@sha256:168c30e20fbba0c2e8199fca7a8aa2640e8cc1a62f8b05b1958897796fdb38f1
JAVA=eclipse-temurin:25-jre-alpine@sha256:69c2a26e9894016e274c880fa542956d005b3755f84db765145185e87405bd89
OUT=data/maps/photon
JAR=$OUT/photon-$PHOTON.jar
NAME=rh-nominatim-build
PASSWORD=local-build # of a database that lives for these minutes, with no port open

[ -f data/maps/malaysia.osm.pbf ] || { echo "no OSM extract: run make maps-tiles first" >&2; exit 1; }
mkdir -p "$OUT"
if [ ! -f "$JAR" ]; then
	curl -fL --retry 5 -o "$JAR.part" "https://github.com/komoot/photon/releases/download/$PHOTON/photon-$PHOTON.jar"
	mv "$JAR.part" "$JAR"
fi
echo "$PHOTON_SHA  $JAR" | shasum -a 256 -c -

docker rm -fv $NAME >/dev/null 2>&1 || true
trap 'docker rm -fv $NAME >/dev/null 2>&1 || true' EXIT
docker run -d --name $NAME --shm-size=1g -v "$PWD/data/maps/malaysia.osm.pbf:/extract.osm.pbf:ro" \
	-e PBF_PATH=/extract.osm.pbf -e NOMINATIM_PASSWORD=$PASSWORD -e FREEZE=true -e THREADS="${THREADS:-6}" \
	-e POSTGRES_SHARED_BUFFERS=1GB -e POSTGRES_MAINTENANCE_WORK_MEM=1GB -e POSTGRES_AUTOVACUUM_WORK_MEM=256MB \
	-e POSTGRES_EFFECTIVE_CACHE_SIZE=3GB "$NOMINATIM" >/dev/null
echo "Nominatim reads the extract; follow it with: docker logs -f $NAME"
until docker logs $NAME 2>&1 | grep -q "Nominatim is ready to accept requests"; do
	[ "$(docker inspect -f '{{.State.Running}}' $NAME)" = true ] || { docker logs --tail 30 $NAME >&2; exit 1; }
	sleep 5
done

rm -rf "$OUT/next"
mkdir "$OUT/next"
docker run --rm --network container:$NAME -v "$PWD/$OUT:/photon" "$JAVA" \
	java -Xmx2g -jar "/photon/photon-$PHOTON.jar" import -data-dir /photon/next \
	-host 127.0.0.1 -user nominatim -password $PASSWORD -languages ms,en,zh

# Photon must not run on files that change under it: stop it, swap, and `make maps-search` starts it again.
docker compose -f deploy/local/compose.yaml stop photon
rm -rf "$OUT/photon_data"
mv "$OUT/next/photon_data" "$OUT/photon_data"
rmdir "$OUT/next"
du -sh "$OUT/photon_data"
