#!/bin/bash
# Creates every topic in topics.txt if missing (auto-creation is off, as in MSK).
set -euo pipefail
bs=kafka:29092
while read -r topic parts _; do
  [[ -z "$topic" || "$topic" == \#* ]] && continue
  /opt/kafka/bin/kafka-topics.sh --bootstrap-server "$bs" --create --if-not-exists \
    --topic "$topic" --partitions "$parts" --replication-factor 1 >/dev/null
  echo "topic $topic ($parts)"
done < /init/topics.txt
