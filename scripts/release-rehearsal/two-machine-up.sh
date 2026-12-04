#!/bin/bash
# Two-machine sandbox: local relay (serving this bundle's dashboard) and
# daemons alpha (home) and desk, in containers, with a THROWAWAY key.
# Never relay.repowire.io, never the live key.
set -eu
SHA=${1:?full checked SHA}
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
ROOT=${REHEARSAL_WORKTREE:-$(cd "$SCRIPT_DIR/../.." && pwd)}
ROOT=$(cd "$ROOT" && pwd -P)
[ "$(git -C "$ROOT" rev-parse HEAD)" = "$SHA" ] || { echo "ABORT: checkout differs from checked SHA"; exit 1; }
[ -z "$(git -C "$ROOT" status --porcelain --untracked-files=no)" ] || { echo "ABORT: tracked edits"; exit 1; }
for port in 18700 18701 18702; do
 lsof -nP -iTCP:$port -sTCP:LISTEN >/dev/null 2>&1 && { echo "ABORT: $port occupied"; exit 1; }
done
BUNDLE=${BUNDLE:?exact built bundle directory}
[ "$(cat "$BUNDLE/source-sha")" = "$SHA" ] || { echo "ABORT: bundle SHA mismatch"; exit 1; }
[ -x "$BUNDLE/repowire" ] && [ -d "$BUNDLE/web/out" ] || exit 1
SP=${REHEARSAL_DIR:?new isolated directory}
[ ! -e "$SP" ] || { echo "ABORT: rehearsal directory exists"; exit 1; }
docker ps -a --filter name=rwm- -q | grep -q . && { echo "ABORT: rwm- containers exist"; exit 1; }
case "$SP" in "$ROOT"/.rehearsal/*) ;; *) echo "ABORT: directory outside owned artifacts"; exit 1;; esac
mkdir -p "$SP/relaydata" "$SP/web"
chmod 700 "$SP"
cd "$ROOT"
BASE=$(sed -n 's/^var Version = "\(.*\)"/\1/p' daemon-go/cli/commands.go); V=${BASE%.*}.$(( ${BASE##*.} + 1 ))-dev.$SHA
cd daemon-go
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w -X github.com/repowire/repowire/daemon-go/cli.Version=$V" -o $SP/repowire .
cp -R "$BUNDLE/web/out" "$SP/web/out"
KEY="rw_rehearsal-$(openssl rand -hex 12)"; echo "$KEY" > $SP/key
for m in alpha desk; do mkdir -p $SP/$m/.repowire; printf 'daemon:\n    host: 0.0.0.0\n    port: 8377\nexperiments:\n    sqlite_state: true\nrelay:\n    enabled: true\n    url: ws://rwm-relay:80\n    api_key: %s\n' "$KEY" > $SP/$m/.repowire/config.yaml; done
docker network inspect rwm >/dev/null 2>&1 && { echo "ABORT: rwm network exists"; exit 1; }
docker network create --label io.repowire.rehearsal="$SHA" rwm >/dev/null
docker run -d --label io.repowire.rehearsal="$SHA" --name rwm-relay --network rwm -v $SP:/r -e REPOWIRE_RELAY_STATE_DB=/r/relaydata/relay.db -e REPOWIRE_WEB_OUT=/r/web/out -p 127.0.0.1:18700:80 alpine:3.20 /r/repowire relay start --host 0.0.0.0 --port 80 >/dev/null
sleep 2
docker run -d --label io.repowire.rehearsal="$SHA" --name rwm-alpha --hostname alpha --network rwm -v $SP:/r -e HOME=/r/alpha -p 127.0.0.1:18701:8377 alpine:3.20 /r/repowire serve >/dev/null
sleep 3
docker run -d --label io.repowire.rehearsal="$SHA" --name rwm-desk --hostname desk --network rwm -v $SP:/r -e HOME=/r/desk -p 127.0.0.1:18702:8377 alpine:3.20 /r/repowire serve >/dev/null
sleep 4
for p in 18701 18702; do curl -s -m 3 localhost:$p/health | python3 -c "import json,sys;d=json.load(sys.stdin);r=d.get('relay',{});print($p, d['status'], 'relay', r.get('connected'), 'home', r.get('home'), r.get('home_id'))"; done
curl -s -H "X-API-Key: $KEY" localhost:18700/api/v1/machines | python3 -c "import json,sys;d=json.load(sys.stdin);print('home_id',d['home_id']);[print(' ',r['id'],r['home'],r.get('version')) for r in d['machines']]"
echo "SP=$SP"
