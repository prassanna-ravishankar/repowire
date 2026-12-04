#!/usr/bin/env bash
# Resource-heavy: run only after orchestration clears load and candidate SHA.
set -euo pipefail
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
ROOT=${REHEARSAL_WORKTREE:-$(cd "$SCRIPT_DIR/../.." && pwd)}
ROOT=$(cd "$ROOT" && pwd -P)
SHA=${1:?full checked SHA}
[ "$(git -C "$ROOT" rev-parse HEAD)" = "$SHA" ] || exit 1
[ -z "$(git -C "$ROOT" status --porcelain --untracked-files=no)" ] || { echo 'ABORT: tracked edits'; exit 1; }
D="$ROOT/.rehearsal/bundle-$SHA"
[ ! -e "$D" ] || { echo 'ABORT: bundle exists'; exit 1; }
mkdir -p "$D/web"
(cd "$ROOT/web" && npm ci && npm test -- --run && npm run build)
cp -R "$ROOT/web/out" "$D/web/out"
(cd "$ROOT/daemon-go" && go vet ./... && go test -race -count=1 ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/repowire/repowire/daemon-go/cli.Version=0.22.3-dev.${SHA:0:8}" -o "$D/repowire" .)
printf '%s\n' "$SHA" > "$D/source-sha"
python3 "$SCRIPT_DIR/manifest.py" "$ROOT" "$D/repowire" > "$D/manifest.json"
"$D/repowire" --version
