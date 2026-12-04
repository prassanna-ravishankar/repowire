#!/usr/bin/env bash
# Only an owned sandbox, with the saved exact tmux PID and socket.
set -euo pipefail
H=${1:?absolute sandbox HOME}
H=$(cd "$H" && pwd -P)
[ "$H" != "$HOME" ] && [ -f "$H/.release-rehearsal" ] || { echo 'ABORT: unowned HOME'; exit 1; }
SOCK="$H/t/tmux-$(id -u)/default"
if [ -S "$SOCK" ]; then
 [ -f "$H/tmux.pid" ] || { echo 'ABORT: no tmux PID proof'; exit 1; }
 actual=$(env -i HOME="$H" PATH=/opt/homebrew/bin:/usr/bin:/bin tmux -S "$SOCK" list-sessions -F '#{pid}' | head -1)
 [ "$actual" = "$(cat "$H/tmux.pid")" ] || { echo 'ABORT: tmux PID mismatch'; exit 1; }
 env -i HOME="$H" PATH=/opt/homebrew/bin:/usr/bin:/bin tmux -S "$SOCK" kill-server
fi
if [ -f "$H/daemon.pid" ]; then
 pid=$(cat "$H/daemon.pid")
 case "$pid" in ''|*[!0-9]*) echo 'ABORT: invalid daemon PID'; exit 1;; esac
 if kill -0 "$pid" 2>/dev/null; then
  command=$(ps -p "$pid" -o command=)
  case "$command" in "$H/.local/bin/repowire serve"|"$H/dist/repowire serve") ;; *) echo 'ABORT: daemon PID ownership mismatch'; exit 1;; esac
  kill "$pid"
 fi
fi
# Keep artifacts rather than broadly matching/killing processes or deleting HOME.
echo "Owned processes stopped; retained $H for inspection"
