#!/usr/bin/env bash
# Prepare a fresh sandbox from an already built, SHA-pinned bundle.
set -euo pipefail
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
ROOT=${REHEARSAL_WORKTREE:-$(cd "$SCRIPT_DIR/../.." && pwd)}
ROOT=$(cd "$ROOT" && pwd -P)
N="$SCRIPT_DIR"
SHA=${1:?full checked SHA}; BUNDLE=${2:?bundle}; H=${3:?short absolute sandbox HOME}
[ "$(git -C "$ROOT" rev-parse HEAD)" = "$SHA" ] || { echo 'ABORT: SHA mismatch'; exit 1; }
case "$H" in /*) ;; *) exit 1;; esac
[ "$H" != "$HOME" ] && [ ! -e "$H" ] || { echo 'ABORT: sandbox exists'; exit 1; }
[ ${#H} -lt 45 ] || { echo 'ABORT: macOS socket path too long'; exit 1; }
lsof -nP -iTCP:8378 -sTCP:LISTEN >/dev/null 2>&1 && { echo 'ABORT: 8378 occupied'; exit 1; }
[ -x "$BUNDLE/repowire" ] && [ -d "$BUNDLE/web/out" ] || exit 1
[ "$(cat "$BUNDLE/source-sha")" = "$SHA" ] || { echo 'ABORT: bundle provenance mismatch'; exit 1; }
mkdir -p "$H/bin" "$H/dist/web" "$H/.repowire" "$H/projects"
chmod 700 "$H"
touch "$H/.release-rehearsal"
cp "$BUNDLE/repowire" "$H/dist/"
cp -R "$BUNDLE/web/out" "$H/dist/web/"
cp "$N/fake-claude.py" "$H/bin/claude"; chmod +x "$H/bin/claude"
for name in fakeapp fakesurface; do
 (cd "$ROOT/daemon-go" && go build -o "$H/bin/$name" "$N/$name.go")
done
umask 077
printf 'daemon:\n    host: 127.0.0.1\n    port: 8378\n    auth_token: %s\n    mcp_http:\n        enabled: true\n        bind: localhost-only\n    spawn:\n        commands:\n            claude-code: claude\n        allowed_paths:\n            - ~/projects\nexperiments:\n    sqlite_state: true\nrouting:\n    strategy: static\nrelay:\n    enabled: false\ntelegram:\n    enabled: false\nslack:\n    enabled: false\n' "$(openssl rand -hex 16)" > "$H/.repowire/config.yaml"
shasum -a 256 "$H/.repowire/config.yaml" | cut -d ' ' -f1 > "$H/config.sha256"
echo "Prepared $H; run H='$H' bash '$N/smoke.sh'"
