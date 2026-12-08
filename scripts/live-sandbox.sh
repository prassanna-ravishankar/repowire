# Source this for a live test against a throwaway daemon:
#   source scripts/live-sandbox.sh [dir] [port]
# It never reaches the live mesh: TMUX and TMUX_PANE are unset, so neither
# this shell nor a daemon started from it can find the live tmux server;
# TMUX_TMPDIR and SB_SOCK name the sandbox's own tmux socket; the daemon gets
# its own HOME, port and random token. Run repowire as `sb_repowire ...` (it
# sets HOME, so even --help never prints the real token) and tmux as
# `sb_tmux ...` (always -S).
SB="${1:-$(mktemp -d)}"
SB_PORT="${2:-18477}"
mkdir -p "$SB/home" "$SB/tmx"
unset TMUX TMUX_PANE
export TMUX_TMPDIR="$SB/tmx"
export SB SB_PORT SB_SOCK="$SB/tmx/sandbox.sock"
export REPOWIRE_AUTH_TOKEN="$(openssl rand -hex 24)"
export REPOWIRE_DAEMON_URL="http://127.0.0.1:$SB_PORT"
# Commands that read the address from config (status --check) use the port.
export REPOWIRE_DAEMON__PORT="$SB_PORT"
export REPOWIRE_DAEMON_WS_URL="ws://127.0.0.1:$SB_PORT/ws"
sb_repowire() { HOME="$SB/home" "${SB_BIN:-repowire}" "$@"; }
sb_tmux() { tmux -S "$SB_SOCK" "$@"; }
sb_serve() {
	sb_repowire serve --addr "127.0.0.1:$SB_PORT" --db "$SB/home/state.db" --relay-enabled=false >"$SB/daemon.log" 2>&1 &
}
echo "sandbox $SB on :$SB_PORT (tmux socket $SB_SOCK)"
