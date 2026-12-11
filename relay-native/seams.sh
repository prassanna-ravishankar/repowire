#!/usr/bin/env bash
# Seam test for relay-native: the lanes composed. Merges the lane branches onto
# a base in a throwaway worktree (a merge conflict between lanes is itself a
# seam failure), runs the relay under wrangler dev and the conformance suite
# expecting every lane's list plus seams.expected.
#
#   relay-native/seams.sh [lane-branch ...]     (default: the four native/* lanes)
#   BASE=origin/main PORT=8790
set -euo pipefail

base=${BASE:-origin/main}
port=${PORT:-8790}
lanes=("$@")
[ ${#lanes[@]} -gt 0 ] || lanes=(native/a-tunnel native/b-keys native/d-push native/f-dashboard)

repo=$(git rev-parse --show-toplevel)
seams=$(cd "$(dirname "$0")" && pwd)/seams.expected # the integrator's list, beside this script
work=$(mktemp -d)
wt=$work/seams
dev_pid=
cleanup() {
	[ -n "$dev_pid" ] && kill "$dev_pid" 2>/dev/null || true
	git -C "$repo" worktree remove --force "$wt" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

git -C "$repo" fetch -q origin
git -C "$repo" worktree add -q --detach "$wt" "$base"
for lane in "${lanes[@]}"; do
	if git -C "$repo" rev-parse -q --verify "refs/heads/$lane" >/dev/null; then ref=$lane; else ref=origin/$lane; fi
	echo "merge $ref ($(git -C "$repo" rev-parse --short "$ref"))"
	if ! git -C "$wt" merge -q --no-edit "$ref"; then
		echo "SEAM FAIL: $lane does not merge with the lanes before it" >&2
		git -C "$wt" diff --name-only --diff-filter=U >&2
		exit 2
	fi
done

# Lane F serves the dashboard build through an assets binding.
if grep -q '"assets"' "$wt/relay-native/wrangler.jsonc"; then
	(cd "$wt/web" && npm ci --silent && npm run build >/dev/null)
fi
cd "$wt/relay-native"
npm ci --silent
npx wrangler d1 migrations apply RELAY_DB --local >/dev/null
# Lane D's push checks run against a stub APNs, beside the relay's ports.
stub=()
if [ -x conformance/apns-stub.sh ]; then
	conformance/apns-stub.sh $((port + 2))
	stub=(--apns-stub $((port + 2)) --apns-key apns-test.p8)
fi
npx wrangler dev --ip 127.0.0.1 --port "$port" --inspector-port $((port + 1000)) >"$work/dev.log" 2>&1 &
dev_pid=$!
for _ in $(seq 1 90); do curl -sf "http://127.0.0.1:$port/health" >/dev/null && break; sleep 1; done

expect=$work/expect
mkdir -p "$expect"
cp conformance/*.expected "$expect/"
cp "$seams" "$expect/seams.expected"
status=0
uv run -q --with websockets --with httpx --with cryptography python "$wt/scripts/relay-conformance.py" "http://127.0.0.1:$port" --expect "$expect" "${stub[@]}" || status=$?
[ $status -eq 0 ] || tail -30 "$work/dev.log" >&2
exit $status
