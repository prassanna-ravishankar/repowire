#!/usr/bin/env bash
# The app's own client (RepowireKit) against the live relay and daemon, before
# every TestFlight build. Sends the human's messages to a peer and checks them
# through the daemon's records: an image the app's way (upload, then the ask),
# a notify, an ask that must be acked and closed, and transcript paging.
#
# Usage: ios/scripts/live-client-e2e.sh <peer_id> [scenario...]
#   <peer_id> should be a disposable echo peer that acks "[e2e]" asks (see
#   docs/contributing/ios-app.md#live-client-check). E2E_SELF_ACK=1 acks on the
#   target's behalf when the target is your own session.
# Reads relay.url and relay.api_key from ~/.repowire/config.yaml.
set -euo pipefail
cd "$(dirname "$0")/.."
target=${1:?usage: live-client-e2e.sh <peer_id> [image|notify|roundtrip|paging ...]}
shift
config=~/.repowire/config.yaml
key=$(awk '/^relay:/{r=1} r&&/api_key:/{print $2; exit}' "$config")
url=$(awk '/^relay:/{r=1} r&&/url:/{print $2; exit}' "$config" | sed 's#^wss://#https://#; s#^ws://#http://#')
# A rehearsal daemon instead of the relay: E2E_URL=http://127.0.0.1:<port> and
# E2E_BEARER_FILE=<its daemon.auth_token file>.
if [ -n "${E2E_URL:-}" ]; then
  url=$E2E_URL
  export E2E_BEARER=$(cat "${E2E_BEARER_FILE:?E2E_BEARER_FILE names the daemon token file}")
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# A ~650 KB JPEG of noise stands in for a resized photo.
python3 - "$work/noise.png" <<'PY'
import os, struct, sys, zlib
w, h = 900, 700
raw = b"".join(b"\x00" + os.urandom(w * 3) for _ in range(h))
chunk = lambda t, d: struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)
open(sys.argv[1], "wb").write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw, 1)) + chunk(b"IEND", b""))
PY
sips -s format jpeg -s formatOptions 80 "$work/noise.png" --out "$work/e2e.jpg" >/dev/null

(cd LiveE2E && swift build -q)
# Tunnel drops are the relay link's, not the app's: count them over the run and
# report them apart, so a lost reply is not mistaken for an app bug.
log=~/.repowire/daemon.log
before=$( (grep -c "relay: connection lost" "$log" 2>/dev/null) || echo 0)
status=0
E2E_IMAGE="$work/e2e.jpg" LiveE2E/.build/debug/repowire-e2e "$url" "$key" "$target" "$@" || status=$?
after=$( (grep -c "relay: connection lost" "$log" 2>/dev/null) || echo 0)
echo "relay tunnel drops during the run: $((after - before))"
exit $status
