#!/usr/bin/env bash
# Points a local relay-native at the conformance suite's stub APNs: writes a
# throwaway P-256 key (apns-test.p8) and .dev.vars into the current directory
# (relay-native/, or a seams worktree's). Run conformance with
#   --apns-stub PORT --apns-key apns-test.p8   (uv: --with cryptography)
# Used by CI and seams.sh, so both run the push checks the same way.
set -euo pipefail
port=${1:?usage: apns-stub.sh PORT}
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out apns-test.p8 2>/dev/null
{
	echo "APNS_KEY=$(grep -v -- ----- apns-test.p8 | tr -d '\n')"
	echo "APNS_TEAM_ID=TEAMCONF01"
	echo "APNS_KEY_ID=KEYCONF001"
	echo "APNS_TOPIC=io.repowire.conformance"
	echo "APNS_ENDPOINT=http://127.0.0.1:$port"
} >.dev.vars
