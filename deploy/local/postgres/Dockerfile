# syntax=docker/dockerfile:1.7
# PostgreSQL + PostGIS for the local stack, native on arm64 (Apple Silicon) and amd64.
#
# The official postgis/postgis images are published for amd64 only, so this builds the same
# thing from official parts: the multi-arch postgres image plus PostGIS from the PostgreSQL
# project's own Debian repository (apt.postgresql.org).
#
# PostGIS is installed from a pinned package file, not "whatever apt has today": PGDG
# rebuilds PostGIS against each new PostgreSQL minor, and a build for a newer minor will
# not load into an older server (undefined symbol). Build pgdg13+1 (30 Oct 2026) loads into
# 17.11; the later +2 and dfsg-2 builds need symbols that arrived with 17.12
# (heap_datum_check, DatumGetHeapTupleHeader).
# To upgrade, bump the postgres tag and pick the matching PostGIS build from
# https://apt.postgresql.org/pub/repos/apt/pool/main/p/postgis/ (pgdg13 = Debian 13, trixie),
# then update the checksums. Both must be at least two weeks old. The files are fetched from
# apt-archive.postgresql.org, which keeps every build: the live pool drops a build once a newer
# one is out, which broke fresh builds on 2026-12-17.
FROM postgres:17.11-trixie
ARG POOL=https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/postgis
ARG BUILD=3.7.0%2Bdfsg-1.pgdg13%2B1
ADD --checksum=sha256:94237d5883331cd80c5481bd71b0b8563b6640a226c24dfbd0cfee3cdba5e74b \
    ${POOL}/postgresql-17-postgis-3_${BUILD}_arm64.deb /tmp/postgis-arm64.deb
ADD --checksum=sha256:1e291daac1300bf286e2743f4724ad03efbf27d5c3f0f76352cbf2f136a54cb2 \
    ${POOL}/postgresql-17-postgis-3_${BUILD}_amd64.deb /tmp/postgis-amd64.deb
ADD --checksum=sha256:9b1ce52d36b4308c603e902ab38416c3257333c8a23600ebd98dac3459946fbb \
    ${POOL}/postgresql-17-postgis-3-scripts_${BUILD}_all.deb /tmp/postgis-scripts.deb
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends "/tmp/postgis-$(dpkg --print-architecture).deb" /tmp/postgis-scripts.deb; \
    apt-mark hold postgresql-17-postgis-3 postgresql-17-postgis-3-scripts; \
    rm -rf /var/lib/apt/lists/* /tmp/*.deb
