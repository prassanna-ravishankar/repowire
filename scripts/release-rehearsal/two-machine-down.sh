#!/usr/bin/env bash
# Refuse existing containers or network without the exact run ownership label.
set -euo pipefail
SHA=${1:?full checked run SHA}
for c in rwm-alpha rwm-desk rwm-relay; do
 if docker container inspect "$c" >/dev/null 2>&1; then
  owner=$(docker inspect -f '{{index .Config.Labels "io.repowire.rehearsal"}}' "$c")
  [ "$owner" = "$SHA" ] || { echo "ABORT: $c belongs to another run"; exit 1; }
 fi
done
if docker network inspect rwm >/dev/null 2>&1; then
 owner=$(docker network inspect -f '{{index .Labels "io.repowire.rehearsal"}}' rwm)
 [ "$owner" = "$SHA" ] || { echo 'ABORT: network belongs to another run'; exit 1; }
fi
for c in rwm-alpha rwm-desk rwm-relay; do
 if docker container inspect "$c" >/dev/null 2>&1; then docker rm -f "$c" >/dev/null; fi
done
if docker network inspect rwm >/dev/null 2>&1; then docker network rm rwm >/dev/null; fi
