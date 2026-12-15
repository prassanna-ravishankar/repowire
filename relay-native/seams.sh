#!/usr/bin/env bash
# Seam test for relay-native: the lanes composed. Merges the lane branches onto
# a base in a throwaway worktree (a merge conflict between lanes is itself a
# seam failure), runs the relay under wrangler dev and the conformance suite
# expecting every lane's list plus seams.expected.
#
#   relay-native/seams.sh [lane-branch ...]   (default: every open native/* PR into main)
#   relay-native/seams.sh --base-only          (base alone: what main holds today)
#   BASE=origin/main PORT=<port>  (default: a free ephemeral port)
# A lane is taken from origin when it is pushed there, else from a local branch.
set -euo pipefail

base=${BASE:-origin/main}
# Free ephemeral ports by default: concurrent runs never share one, and none
# falls in the lanes' assigned ranges (8791-8796, 9291-9296).
free_port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
port=${PORT:-$(free_port)}
inspector_port=$(free_port)
lanes=("$@")
if [ "${1:-}" = --base-only ]; then
	lanes=()
elif [ ${#lanes[@]} -eq 0 ]; then
	# Open lane PRs into main, oldest first; stacked PRs come in with their base.
	while IFS= read -r b; do lanes+=("$b"); done < <(gh pr list --base main --state open --json headRefName,number -q 'sort_by(.number) | .[] | select(.headRefName | startswith("native/")) | .headRefName')
fi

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
for lane in "${lanes[@]+"${lanes[@]}"}"; do
	if git -C "$repo" rev-parse -q --verify "refs/remotes/origin/$lane" >/dev/null; then ref=origin/$lane; else ref=$lane; fi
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
# The composed tree's own .dev.vars: the stub APNs on a free port (lanes
# hold 879x) and MCP test auth. Missing, the run would quietly skip lane D's
# and lane C's checks and report them LOST: refuse instead.
if [ ! -x conformance/dev-vars.sh ]; then
	echo "SEAM FAIL: the composed tree has no relay-native/conformance/dev-vars.sh" >&2
	exit 2
fi
stub_port=$(free_port)
conformance/dev-vars.sh "$port" "$stub_port"
stub=(--apns-stub "$stub_port" --apns-key apns-test.p8 --mcp-test-auth)
# A relay already on the port would be tested in place of this one.
if curl -s -o /dev/null "http://127.0.0.1:$port/"; then
	echo "SEAM FAIL: port $port already answers (another seams run?); set PORT or leave it unset" >&2
	exit 2
fi
npx wrangler dev --ip 127.0.0.1 --port "$port" --inspector-port "$inspector_port" >"$work/dev.log" 2>&1 &
dev_pid=$!
for _ in $(seq 1 90); do curl -sf "http://127.0.0.1:$port/health" >/dev/null && break; sleep 1; done
if ! curl -sf "http://127.0.0.1:$port/health" >/dev/null; then
	echo "SEAM FAIL: the composed relay never came up; see $work/dev.log" >&2
	tail -20 "$work/dev.log" >&2
	exit 2
fi

expect=$work/expect
mkdir -p "$expect"
cp conformance/*.expected "$expect/"
cp "$seams" "$expect/seams.expected"
status=0
uv run -q --with websockets --with httpx --with cryptography python "$wt/scripts/relay-conformance.py" "http://127.0.0.1:$port" --expect "$expect" "${stub[@]}" || status=$?
[ $status -eq 0 ] || tail -30 "$work/dev.log" >&2
exit $status
