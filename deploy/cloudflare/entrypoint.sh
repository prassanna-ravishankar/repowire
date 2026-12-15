#!/bin/sh
# Restore the relay's state from its replica (a fresh disk has none), then run
# the relay under Litestream, which forwards SIGTERM to it (the relay drains,
# closing daemons with 1012) and makes a final sync before exiting.
#
# Litestream is not exec'd: this shell stays as PID 1 to pass it one SIGTERM
# only. A second one (the Relay object's, and the Containers platform's own
# on shutdown or eviction) interrupts Litestream's final sync, which then
# exits 1 with its last writes never replicated. Repeats are ignored while
# the sync runs, and the shell exits with Litestream's own status.
set -eu
: "${REPLICA_URL:?REPLICA_URL is required: the relay keeps no state without it}"
# REQUIRE_REPLICA (set and not 0; production): a replica that cannot be
# restored, missing or unreachable, stops the relay here, so it never serves
# from empty state. Unset (the shadow) or 0 (a first boot on an empty
# replica), a missing replica starts an empty database.
if [ "${REQUIRE_REPLICA:-0}" != 0 ]; then
	litestream restore -config /etc/litestream.yml -if-db-not-exists /data/relay.db
else
	litestream restore -config /etc/litestream.yml -if-db-not-exists -if-replica-exists /data/relay.db
fi

stopping=
child=
forward() {
	[ -n "$stopping" ] && return
	stopping=1
	# Before Litestream has started there is no one to tell yet: the check
	# after the start below delivers this TERM.
	[ -n "$child" ] && kill -TERM "$child" 2>/dev/null || true
}
trap forward TERM INT
litestream replicate -config /etc/litestream.yml -exec "repowire advanced relay start --host 0.0.0.0 --port 8000" &
child=$!
# A TERM that came between the trap and the line above: deliver it once now.
[ -n "$stopping" ] && kill -TERM "$child" 2>/dev/null || true

# A trapped signal interrupts wait (status above 128) while Litestream still
# runs; wait again until it has exited. kill -0 holds for an exited but not
# yet reaped child too, so its real status is always collected.
set +e
status=0
while kill -0 "$child" 2>/dev/null; do
	wait "$child"
	status=$?
done
exit "$status"
