#!/usr/bin/env bash
# Repowire rollout smoke test against an ISOLATED instance (never the live daemon).
# Sandbox: HOME=$H (config/state/cache), its own tmux server on the socket $SOCK,
# port 8378, no relay/telegram/slack. Fake agents run the real hook binary.
# The sandbox config carries a throwaway daemon.auth_token; every request here
# sends it, and the operator actions accept nothing else.
# SCHEMA is the build's schema (18 for v0.21.3); 19 adds provenance checks.
set -u
H=${H:-$HOME/.rwsmoke}
case "$H" in /*) ;; *) echo "ABORT: absolute sandbox HOME required"; exit 1;; esac
[ "$H" != "$HOME" ] && [ -f "$H/.release-rehearsal" ] || { echo "ABORT: unowned sandbox"; exit 1; }
[ "$(shasum -a 256 "$H/.repowire/config.yaml" | cut -d ' ' -f1)" = "$(cat "$H/config.sha256")" ] || { echo "ABORT: generated sandbox config changed"; exit 1; }
API=localhost:8378
lsof -nP -iTCP:8378 -sTCP:LISTEN >/dev/null 2>&1 && { echo "ABORT: 8378 occupied"; exit 1; }
BIN=$H/dist/repowire
SCHEMA=24
[ "${EXPECTED_SCHEMA:-24}" = 24 ] || exit 1
PASS=0 FAIL=0
TOK=$(awk '$1 == "auth_token:" {print $2}' $H/.repowire/config.yaml)
[ -n "$TOK" ] || { echo "ABORT: the sandbox config needs daemon.auth_token (see the runbook)"; exit 1; }
curl() { command curl -H "Authorization: Bearer $TOK" "$@"; }
# Every tmux call names the sandbox socket. tmux falls back to the LIVE default
# server when the directory TMUX_TMPDIR names is missing; on 2026-11-25 a
# teardown's kill-server took down every live peer that way. The sandbox
# daemon reaches tmux only through TMUX_TMPDIR (it spawns and kills panes),
# so nothing sandboxed runs unless $SOCK exists inside $H and is not the live
# server (sandbox_tmux checks that once, at the start).
SOCK=$H/t/tmux-$(id -u)/default
sock_ok() {
    case "$SOCK" in "$H"/*) ;; *) return 1 ;; esac
    [ -S "$SOCK" ]
}
refuse() { echo "ABORT: sandbox tmux socket $SOCK is missing; refusing: $*" >&2; exit 1; }
T() { sock_ok || refuse "tmux $*"; env -i HOME=$H PATH=/opt/homebrew/bin:/usr/bin:/bin tmux -S "$SOCK" "$@"; }
# The sandbox's environment, for the daemon and for the tmux server it spawns
# into (a tmux server keeps the environment of the client that started it,
# so spawned panes find the fake agents in $H/bin only if it is this one).
sandbox_env() { env -i HOME=$H PATH=$H/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin TMUX_TMPDIR=$H/t LANG=en_US.UTF-8 RW_BIN=$BIN RW_TOKEN=$TOK "$@"; }
rw() { sock_ok || refuse "$*"; sandbox_env "$@"; }
# sandbox_tmux starts the sandbox's own tmux server on $SOCK and proves it is
# not the live one before anything else touches tmux.
sandbox_tmux() {
    [ ! -e "$SOCK" ] || { echo "ABORT: sandbox socket already exists"; exit 1; }
    mkdir -p "$(dirname "$SOCK")" && chmod 700 "$(dirname "$SOCK")"
    sandbox_env tmux -S "$SOCK" new-session -d -s guard "sleep 86400" || { echo "ABORT: could not start the sandbox tmux server"; exit 1; }
    local mine live
    mine=$(T list-sessions -F '#{pid}' | head -1)
    live=$(command tmux list-sessions -F '#{pid}' 2>/dev/null | head -1 || true)
    [ -n "$mine" ] && [ "$mine" != "$live" ] || { echo "ABORT: the sandbox tmux server ($mine) is the live one ($live)"; exit 1; }
}
post() { curl -s -X POST "$API$1" -H 'content-type: application/json' -d "$2"; }
code() { curl -s -o /dev/null -w '%{http_code}' -X POST "$API$1" -H 'content-type: application/json' -d "$2"; }
check() { if eval "$2"; then PASS=$((PASS+1)); echo "PASS  $1"; else FAIL=$((FAIL+1)); echo "FAIL  $1"; fi; }
wait_for() { local i; for i in $(seq 1 "${2:-20}"); do eval "$1" && return 0; sleep 1; done; return 1; }
pid_of() { curl -s $API/peers | python3 -c "import json,sys;d=json.load(sys.stdin);print(next((p['peer_id'] for p in d.get('peers',d) if p['display_name']=='$1'),''))"; }
field() { python3 -c "import json,sys;d=json.load(sys.stdin);print(d.get('$1',''))"; }
peer_field() { curl -s $API/peers/$1 | python3 -c "import json,sys;p=json.load(sys.stdin);p=p.get('peer',p);print(p.get('$2') or '')"; }
pane_pid() { T display -p -t "$1" '#{pane_pid}' 2>/dev/null; }
hook_pid() { cat $H/.cache/repowire/logs/ws-hook-${1#%}.pid 2>/dev/null; }
inbox() { cat $H/logs/inbox-$1.log 2>/dev/null; }

echo "== 0. isolated daemon"
if curl -s -m 1 $API/health >/dev/null; then
    echo "ABORT: something already serves $API (a stray from an earlier run?). Run teardown.sh first."; exit 1
fi
mkdir -p $H/logs $H/i $H/t $H/projects/{alpha,beta,gamma,delta}
sandbox_tmux
T list-sessions -F '#{pid}' | head -1 > "$H/tmux.pid"
# Started the way launchd starts the live daemon: through the launcher symlink
# (install.sh and setup make ~/.local/bin/repowire one) with cwd /. Running
# $BIN directly, or from a checkout, finds web/out by accident (#757).
mkdir -p $H/.local/bin && ln -sfn $BIN $H/.local/bin/repowire
rw sh -c "cd / && nohup $H/.local/bin/repowire serve > $H/logs/daemon.log 2>&1 & echo \$! > $H/daemon.pid"
wait_for "curl -s $API/health >/dev/null"
check "daemon healthy on 8378 at schema $SCHEMA" '[ "$(curl -s $API/health | field schema_version)" = $SCHEMA ]'
check "relay disabled" 'grep -q "relay=false" $H/logs/daemon.log'
check "dashboard served through the launcher (#757)" 'curl -s $API/dashboard | grep -q "<html" && ! curl -s $API/dashboard | grep -q "Dashboard not found"'

echo "== 1. spawn three fake claude-code peers (real SessionStart hook + ws-hook)"
for p in alpha beta gamma; do post /spawn "{\"path\":\"$H/projects/$p\",\"backend\":\"claude-code\",\"circle\":\"smoke\"}" >/dev/null; done
wait_for '[ -n "$(pid_of alpha-claude-code)" ] && [ -n "$(pid_of beta-claude-code)" ] && [ -n "$(pid_of gamma-claude-code)" ]' 30
A=$(pid_of alpha-claude-code) B=$(pid_of beta-claude-code) C=$(pid_of gamma-claude-code)
check "three peers registered through the hook" '[ -n "$A" ] && [ -n "$B" ] && [ -n "$C" ]'
APANE=$(peer_field $A pane_id) BPANE=$(peer_field $B pane_id)
wait_for '[ -n "$(hook_pid $APANE)" ]' 10
check "pane metadata records agent_pid and agent_started (#544)" 'python3 -c "import json;d=json.load(open(\"$H/.cache/repowire/logs/ws-hook-${APANE#%}.meta.json\"));assert d[\"agent_pid\"] and d[\"agent_started\"]"'

echo "== 2. ask / ack"
CID=$(post /ask "{\"from_peer\":\"$A\",\"to_peer\":\"$B\",\"text\":\"smoke: what is 2+2?\"}" | field correlation_id)
check "ask accepted" '[ -n "$CID" ]'
wait_for 'inbox beta | grep -q "what is 2+2"' 10
check "ask reached beta's native inbox with message-id" 'inbox beta | grep -q "message-id="'
check "ack accepted" '[ "$(code /ack "{\"correlation_id\":\"$CID\",\"from_peer\":\"$B\",\"message\":\"four\"}")" = 200 ]'
wait_for 'inbox alpha | grep -q four' 10
check "reply reached alpha exactly once" '[ "$(inbox alpha | grep -c four)" = 1 ]'

echo "== 3. delegate"
CID=$(post /ask "{\"from_peer\":\"$A\",\"to_peer\":\"$B\",\"text\":\"smoke: capital of France?\"}" | field correlation_id)
wait_for 'inbox beta | grep -q "capital of France"' 10
check "delegate beta -> gamma" '[ "$(code /asks/$CID/delegate "{\"to_peer\":\"$C\",\"from_peer\":\"$B\",\"note\":\"geography\"}")" = 200 ]'
wait_for 'inbox gamma | grep -q "delegated by @beta"' 10
check "gamma got the delegated ask from beta" 'inbox gamma | grep -q "delegated by @beta"'
check "former holder beta's ack is refused (409)" '[ "$(code /ack "{\"correlation_id\":\"$CID\",\"from_peer\":\"$B\",\"message\":\"x\"}")" = 409 ]'
check "gamma's ack accepted" '[ "$(code /ack "{\"correlation_id\":\"$CID\",\"from_peer\":\"$C\",\"message\":\"Paris\"}")" = 200 ]'
wait_for 'inbox alpha | grep -q Paris' 10
check "alpha got exactly one reply, via @beta" '[ "$(inbox alpha | grep -c Paris)" = 1 ] && inbox alpha | grep Paris | grep -q "via @beta"'

echo "== 3b. operator actions: token only (#588), provenance and visibility (schema 19)"
CID=$(post /ask "{\"from_peer\":\"$A\",\"to_peer\":\"$B\",\"text\":\"smoke: who owns the release?\"}" | field correlation_id)
wait_for 'inbox beta | grep -q "who owns the release"' 10
check "an action without the token is refused (401)" '[ "$(command curl -s -o /dev/null -w "%{http_code}" -X POST $API/wire/threads/$CID/nudge -H "content-type: application/json" -d "{}")" = 401 ]'
check "operator nudge accepted" 'rw $BIN wire nudge $CID --note "smoke nudge" | grep -q "\"action\": \"nudge\""'
wait_for 'inbox beta | grep -q "nudge from the operator"' 10
check "beta got the nudge" 'inbox beta | grep -q "nudge from the operator: ask #$CID"'
check "operator reassign beta -> gamma" 'rw $BIN wire reassign $CID $C --reason "smoke move" | grep -q "\"holder\": \"gamma-claude-code\""'
wait_for 'inbox gamma | grep -q "reassigned by the operator"' 10
check "gamma got the ask, beta and alpha were told" 'inbox gamma | grep -q "reassigned by the operator from @beta-claude-code" && inbox beta | grep -q "ask #$CID moved to @gamma-claude-code" && inbox alpha | grep -q "your ask #$CID moved from @beta-claude-code"'
if [ "$SCHEMA" -ge 19 ]; then
    show() { rw $BIN wire show $CID --json | python3 -c "import json,sys;t=json.load(sys.stdin);print(t.get('protected_by') or '-', len(t.get('provenance') or []))"; }
    check "the reassigned thread recorded its parties and is not protected" '[ "$(show)" = "- 3" ]'
    check "operator sets beta private" 'rw $BIN wire visibility $B private | grep -q "\"wire_visibility\": \"private\""'
    check "a private former holder protects the thread" '[ "$(show)" = "private 3" ]'
fi
check "former holder beta's ack is refused (409)" '[ "$(code /ack "{\"correlation_id\":\"$CID\",\"from_peer\":\"$B\",\"message\":\"x\"}")" = 409 ]'
check "gamma's ack accepted" '[ "$(code /ack "{\"correlation_id\":\"$CID\",\"from_peer\":\"$C\",\"message\":\"release-owner-gamma\"}")" = 200 ]'
wait_for 'inbox alpha | grep -q release-owner-gamma' 10
check "alpha got gamma's reply once" '[ "$(inbox alpha | grep -c release-owner-gamma)" = 1 ]'
CID=$(post /ask "{\"from_peer\":\"$A\",\"to_peer\":\"$B\",\"text\":\"smoke: still needed?\"}" | field correlation_id)
wait_for 'inbox beta | grep -q "still needed"' 10
check "operator cancel accepted" 'rw $BIN wire cancel $CID --reason "smoke cancel" | grep -q "\"action\": \"cancel\""'
wait_for 'inbox alpha | grep -q "cancelled by the operator"' 10
check "alpha got the reason, beta was told" 'inbox alpha | grep -q "ask #$CID cancelled by the operator" && inbox beta | grep -q "ask #$CID from @alpha-claude-code cancelled by the operator"'
check "beta's late ack is refused (410)" '[ "$(code /ack "{\"correlation_id\":\"$CID\",\"from_peer\":\"$B\",\"message\":\"late\"}")" = 410 ]'

echo "== 4. message pull"
check "gamma switched to pull" '[ "$(post /peers/$C/message-delivery "{\"mode\":\"pull\"}" | field delivery)" = pull ]'
LONG="pull body $(printf 'padding %.0s' $(seq 1 40)) secret-xyz"
post /notify "{\"from_peer\":\"$A\",\"to_peer\":\"$C\",\"text\":\"$LONG\"}" >/dev/null
wait_for 'inbox gamma | grep -q "read_message"' 10
check "gamma got a nudge, not the body" 'inbox gamma | grep -q read_message && ! inbox gamma | grep -q secret-xyz'
MID=$(curl -s "$API/messages?peer=$C" | python3 -c "import json,sys;d=json.load(sys.stdin);m=d.get('messages',d);print(next(x['message_id'] for x in m if x.get('preview','').startswith('pull body')))")
check "message listed for gamma" '[ -n "$MID" ]'
check "read returns the body" 'post "/messages/$MID/read?peer=$C" "{}" | grep -q secret-xyz'

echo "== 5. human inbox catch-up (#480) with a fake Telegram surface"
# The catch-up window starts after the surface's newest push, so give it one first.
rw sh -c "$H/bin/fakesurface ws://$API/ws 4s > $H/logs/surface1.txt" &
sleep 1
post /notify "{\"from_peer\":\"$A\",\"to_peer\":\"telegram\",\"text\":\"live push\"}" >/dev/null
wait
check "surface received a live push" 'grep -q "live push" $H/logs/surface1.txt'
post /notify "{\"from_peer\":\"$A\",\"to_peer\":\"telegram\",\"text\":\"while you were away\"}" >/dev/null
check "reconnecting surface is pushed what it missed" 'rw $H/bin/fakesurface ws://$API/ws 3s | grep -q "while you were away"'

echo "== 6. twin peer_id claim refused (#503)"
TW=$(T new-window -d -P -F '#{pane_id}' -t smoke: -c $H/projects/beta "sleep 600")
TWPID=$(pane_pid $TW)
TWIN=$(post /peers "{\"peer_id\":\"$B\",\"name\":\"beta\",\"path\":\"$H/projects/beta\",\"backend\":\"claude-code\",\"circle\":\"smoke\",\"role\":\"agent\",\"agent_pid\":$TWPID,\"pane_id\":\"$TW\"}" | field peer_id)
check "twin got its own peer_id" '[ -n "$TWIN" ] && [ "$TWIN" != "$B" ]'
check "beta kept its pane" '[ "$(peer_field $B pane_id)" = "$BPANE" ]'
check "peer_id_claim_rejected journaled" '[ -n "$(sqlite3 $H/.repowire/state.db "select 1 from events where type=\"peer_id_claim_rejected\" limit 1")" ]'

echo "== 7. kill_peer kills the right pane, and its ws-hook exits (#529, #551)"
AHOOK=$(hook_pid $APANE)
check "kill alpha reports tmux_killed=true" '[ "$(post /kill-peer "{\"peer_identifier\":\"$A\"}" | field tmux_killed)" = True ]'
check "alpha's pane is gone" '! T list-panes -a -F "#{pane_id}" | grep -qx "$APANE"'
check "beta's pane survives" 'T list-panes -a -F "#{pane_id}" | grep -qx "$BPANE"'
check "alpha's ws-hook exits (no orphan)" 'wait_for "! ps -p $AHOOK >/dev/null" 20'

echo "== 8. a stale peer cannot kill a pane that runs another agent (10-17 scenario)"
STALE=$(post /peers "{\"name\":\"beta\",\"path\":\"$H/projects/beta\",\"backend\":\"claude-code\",\"circle\":\"smoke\",\"role\":\"agent\",\"agent_pid\":${AHOOK:-1}}" | field peer_id)
post /peers/$STALE/offline '{}' >/dev/null
check "kill of the stale peer touches no pane" '[ "$(post /kill-peer "{\"peer_identifier\":\"$STALE\"}" | field tmux_killed)" = None ]'
check "beta's pane still alive" 'T list-panes -a -F "#{pane_id}" | grep -qx "$BPANE"'

echo "== 9. codex-app-server peer: kill ends the thread, no re-register (#530)"
rw sh -c "nohup $H/bin/fakeapp $H/.codex/app-server-control/app-server-control.sock thread-smoke $H/projects/delta > $H/logs/fakeapp.log 2>&1 & echo \$! > $H/fakeapp.pid"
sleep 1
rw sh -c "nohup $BIN codex-bridge > $H/logs/bridge.log 2>&1 & echo \$! > $H/bridge.pid"
wait_for '[ -n "$(pid_of delta-codex)" ]' 15
D=$(pid_of delta-codex)
check "codex thread registered via the bridge" '[ -n "$D" ]'
post /kill-peer "{\"peer_identifier\":\"$D\"}" >/dev/null
wait_for 'grep -q "thread/unsubscribe" $H/logs/fakeapp.log' 10
check "bridge unsubscribed the thread" 'grep -q "thread/unsubscribe" $H/logs/fakeapp.log'
sleep 6
check "no codex peer re-registered" '[ -z "$(pid_of delta-codex)" ] && [ "$(grep -c "registered thread-smoke" $H/logs/bridge.log)" = 1 ]'
kill "$(cat $H/bridge.pid)"; sleep 1
rw sh -c "nohup $BIN codex-bridge >> $H/logs/bridge.log 2>&1 & echo \$! > $H/bridge.pid"
sleep 6
check "still off the mesh after a bridge restart" '[ -z "$(pid_of delta-codex)" ] && [ "$(grep -c "registered thread-smoke" $H/logs/bridge.log)" = 1 ]'

if [ "$SCHEMA" -ge 20 ]; then
echo "== 9b. native session names rename the address (#651)"
# Before the rename: an open ask to beta, and a schedule to beta made by name.
RCID=$(post /ask "{\"from_peer\":\"$C\",\"to_peer\":\"beta-claude-code\",\"text\":\"smoke: across a rename\"}" | field correlation_id)
wait_for 'inbox beta | grep -q "across a rename"' 10
FIRE=$(python3 -c "import datetime as d;print((d.datetime.now(d.timezone.utc)+d.timedelta(seconds=6)).strftime('%Y-%m-%dT%H:%M:%SZ'))")
SID=$(post /schedules "{\"from_peer\":\"$C\",\"to_peer\":\"beta-claude-code\",\"text\":\"scheduled across a rename\",\"fire_at\":\"$FIRE\",\"kind\":\"notify\"}" | field schedule_id)
check "schedule made by name records beta's peer_id" '[ "$(sqlite3 $H/.repowire/state.db "select to_peer_id from schedules where schedule_id=\"$SID\"")" = "$B" ]'
check "beta renamed by its native name" '[ "$(post /session/update "{\"peer_name\":\"$B\",\"native_name\":\"Beta Renamed\"}" | field display_name)" = beta-renamed ]'
check "same peer_id answers to the new name" '[ "$(pid_of beta-renamed)" = "$B" ] && [ -z "$(pid_of beta-claude-code)" ]'
check "peer_renamed journaled once" '[ "$(sqlite3 $H/.repowire/state.db "select count(*) from events where type=\"peer_renamed\" and peer_id=\"$B\"")" = 1 ]'
check "repeating the same native name is a no-op" '[ "$(post /session/update "{\"peer_name\":\"$B\",\"native_name\":\"Beta Renamed\"}" | field display_name)" = beta-renamed ] && [ "$(sqlite3 $H/.repowire/state.db "select count(*) from events where type=\"peer_renamed\" and peer_id=\"$B\"")" = 1 ]'
check "the open ask is still beta's after the rename" 'curl -s "$API/asks/pending?peer_id=$B" | grep -q "$RCID"'
check "beta acks the pre-rename ask (200)" '[ "$(code /ack "{\"correlation_id\":\"$RCID\",\"from_peer\":\"$B\",\"message\":\"ack-after-rename\"}")" = 200 ]'
wait_for 'inbox gamma | grep -q ack-after-rename' 10
check "gamma got the reply" 'inbox gamma | grep -q ack-after-rename'
post /notify "{\"from_peer\":\"$C\",\"to_peer\":\"beta-renamed\",\"text\":\"notify to the new name\"}" >/dev/null
wait_for 'inbox beta | grep -q "notify to the new name"' 10
check "a notify to the new name lands" 'inbox beta | grep -q "notify to the new name"'
check "the old name no longer resolves" '[ "$(code /notify "{\"from_peer\":\"$C\",\"to_peer\":\"beta-claude-code\",\"text\":\"old name\"}")" != 200 ]'
post /notify "{\"from_peer\":\"telegram\",\"to_peer\":\"$B\",\"text\":\"from the phone after a rename\"}" >/dev/null
wait_for 'inbox beta | grep -q "from the phone after a rename"' 10
check "a phone message by peer_id lands after the rename" 'inbox beta | grep -q "from the phone after a rename"'
wait_for 'inbox beta | grep -q "scheduled across a rename"' 15
check "the schedule made by the old name reached the renamed peer" 'inbox beta | grep -q "scheduled across a rename"'
check "a session named telegram gets telegram-2" '[ "$(post /session/update "{\"peer_name\":\"$C\",\"native_name\":\"telegram\"}" | field display_name)" = telegram-2 ]'
fi

echo "== 10. closing the rest"
for id in $B $C $TWIN; do post /kill-peer "{\"peer_identifier\":\"$id\"}" >/dev/null; done
sleep 8
check "no ws-hook left running" '! ps -axo command | grep -q "[.]rwsmoke/dist/repowire ws-hook"'

echo
echo "RESULT: $PASS passed, $FAIL failed"
