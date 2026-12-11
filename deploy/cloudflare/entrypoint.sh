#!/bin/sh
# Restore the relay's state from its replica (a fresh disk has none), then run
# the relay under Litestream, which forwards SIGTERM to it (the relay drains,
# closing daemons with 1012) and makes a final sync before exiting.
set -eu
: "${REPLICA_URL:?REPLICA_URL is required: the relay keeps no state without it}"
litestream restore -config /etc/litestream.yml -if-db-not-exists -if-replica-exists /data/relay.db
exec litestream replicate -config /etc/litestream.yml -exec "repowire advanced relay start --host 0.0.0.0 --port 8000"
