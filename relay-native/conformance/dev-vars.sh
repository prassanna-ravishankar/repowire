#!/usr/bin/env bash
# Writes .dev.vars for a local relay-native under the conformance suite, into
# the current directory (relay-native/, or a seams worktree's):
#   - the stub APNs: a throwaway P-256 key (apns-test.p8) and its endpoint;
#   - this relay's own origin, and MCP test auth (a relay key as the MCP
#     bearer; src/mcp/auth.ts honours it only on a loopback origin);
#   - a throwaway OAUTH_KEY (consent signing, grant user ids).
# Run conformance with --apns-stub APNS_PORT --apns-key apns-test.p8
# (uv: --with cryptography). Used by CI and seams.sh, so both run the same way.
set -euo pipefail
relay_port=${1:?usage: dev-vars.sh RELAY_PORT APNS_PORT}
apns_port=${2:?usage: dev-vars.sh RELAY_PORT APNS_PORT}
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out apns-test.p8 2>/dev/null
{
	echo "APNS_KEY=$(grep -v -- ----- apns-test.p8 | tr -d '\n')"
	echo "APNS_TEAM_ID=TEAMCONF01"
	echo "APNS_KEY_ID=KEYCONF001"
	echo "APNS_TOPIC=io.repowire.conformance"
	echo "APNS_ENDPOINT=http://127.0.0.1:$apns_port"
	echo "OAUTH_ISSUER=http://127.0.0.1:$relay_port"
	echo "MCP_TEST_AUTH=1"
	echo "OAUTH_KEY=$(openssl rand -hex 32)"
} >.dev.vars
