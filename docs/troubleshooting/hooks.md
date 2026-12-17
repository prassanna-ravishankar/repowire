# Hooks not firing

A peer never registers, or stops appearing in `peers` after a session restart. Almost always a hook configuration problem.

## Quick check

```bash
repowire status
repowire status --check
```

If a runtime is detected but its hooks are marked missing, run `repowire setup` again. Re-running is idempotent and will rewrite the hook entries.

`repowire status --check` also checks that the daemon, `tmux`, and `git` are available.
Re-run `repowire setup` to reinstall both runtime integrations and the
server-global tmux lifecycle hooks used for pane exits and renames.

## Per-runtime diagnostics

### Claude Code

1. Open `~/.claude/settings.json`. The `hooks` key should contain entries for `SessionStart`, `UserPromptSubmit`, `Notification`, `Stop`, `StopFailure`, and `SessionEnd`, each pointing at `repowire hook ...`.
2. Confirm `repowire` is on `PATH` for the shell Claude Code was launched from. Hooks shell out, so a missing `repowire` in `PATH` silently no-ops.
3. Start Claude Code in a tmux pane. After your first prompt, run `repowire peers list` in another shell. Peer should appear within a few seconds.
4. On Claude Code 2.1.224+, `/status` should show a `Peer address` and `repowire peers describe NAME` should report `transport: claude-inbox`. If native delivery fails, Repowire logs the socket error under `~/.cache/repowire/logs/ws-hook-*.log` and returns a failed delivery receipt. There is no keystroke fallback.

If the hook reports `pane_identity_mismatch` after tmux has restarted, the pane
id was reused while an ownership record from before the restart remained on
disk. Pane ids are only unique within one tmux server lifetime, so Repowire
discards any record older than the running server's `start_time`, and any
record naming a different tmux session, automatically. It still rejects path or
placement mismatches for records written during the current server's lifetime,
because those records may authorize destructive pane operations.

### Codex

Current Codex releases use App Server for registration, lifecycle, chat,
delivery and reminders, and need no Repowire hook. Check
`repowire daemon status` and `~/.repowire/codex-bridge.log`. An older install
may still have a `repowire hook stop --reminders-only` entry in
`~/.codex/hooks.json`; it does nothing, and `repowire setup` removes it. Codex
releases without `daemon_auto_start` (before 0.158), or with it turned off in
`~/.codex/config.toml`, keep the full hooks transport; `repowire status` then
shows `codex: ... transport=hooks` and a `hooks-only:` line saying how to switch.

If Codex reports "Background server has incompatible feature settings", the
shared App Server is older than the Codex CLI. Re-run `repowire setup` if it
still lists the `io.repowire.codex-app-server` LaunchAgent; otherwise choose
"Restart" in the prompt or run `codex app-server daemon restart`.

### OpenCode

OpenCode does not use shell hooks. It uses a TypeScript plugin at `~/.config/opencode/plugins/repowire.ts`. If the peer never appears:

1. Confirm the plugin file exists and is non-empty.
2. Check OpenCode's log for plugin load errors.
3. Re-run `repowire setup` to rewrite the plugin file.

## Daemon must be running

All hooks shell out to the daemon over HTTP. If the daemon is down, hooks
succeed (they do not block agent startup) but no peer state changes. A later
Claude Code `UserPromptSubmit` repairs a missing pane registration with the
current session's authenticated inbox. It also replaces a connected ws-hook
whose Claude inbox socket belongs to an older process, rather than accepting a
status-only recovery that cannot deliver messages. A failed SessionStart is
never retained as an empty ws-hook identity. See [Daemon unreachable](daemon.md).

## After upgrading `repowire`

Hooks call the installed `repowire` binary. Native upgrades keep the `~/.local/bin/repowire` symlink stable. If you install to a different location, re-run `repowire setup` so hook entries pick up the new path.

A hook keeps its pane's state (metadata, lock, pid record) under `~/.cache/repowire/logs/ws-hook-<server>-<pane>.*`, where `<server>` is derived from the tmux server's socket: the same pane id on two tmux servers is two panes (#1399). State files from earlier versions, keyed by pane id alone, are not read, and `repowire setup` removes them once nothing can still use them (see [`repowire setup`](../reference/cli.md#repowire-setup)). Hooks started before the upgrade keep running but name no tmux server, so the daemon refuses kill, restart and capture for their peers with `rehook_first` until they are replaced: run `repowire peers rehook --stale --apply` once after upgrading.
