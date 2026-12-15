# Ghost peers and stuck busy state

## Ghost peers

A peer shows `online` in `peers` but the agent process is gone (closed terminal, killed tmux pane, crashed runtime). Symptom: routing to it succeeds at the daemon but the agent never sees the message.

Ghosts should now be rare: a clean quit deregisters through the `SessionEnd` hook, and a killed agent is reported by its own ws-hook (`agent_exited`) within seconds. Both retire the peer so a leftover ws-hook cannot reconnect it back to life. A ghost that persists means *both* explicit tiers were missed — for example, the ws-hook itself was SIGKILLed along with the agent, or a network partition during a remote session.

A pane-backed connect is also judged by its agent (#1200): the daemon checks that the `agent_pid` the hook reports runs in the pane's process tree, as kill and restart do. A hook whose agent is not running in its pane is refused: it gets the final error `agent_not_in_pane` and exits, and a peer no live hook holds is marked offline with that reason, which `peers doctor` reports as `HOOK_REFUSED`. The daemon logs `refused connect for <peer> from pane %N agent_pid P (hook build B): agent_not_in_pane`, journals a `pane_claim_rejected` event with outcome `connect_refused`, and counts it in `repowire status` (`hook proof: enforced, N refusals`). A hook that reports no agent pid (built before hook version 2) can prove nothing: it never takes the socket another live hook holds, and gets the final error `unproven_takeover`. With no live hook holding the peer it still connects, with a log line; `repowire peers rehook --stale` replaces such hooks. A new hook for a pane takes over from the old one by handover (#1399): registration, `peers rehook` and the pane link issue a one-time hook epoch bound to the peer and the pane (tmux server and pane id), and only the connect that presents it replaces the hook holding the peer. The daemon then closes the other hooks' sockets on that pane and ignores their offline reports; a connect presenting an older epoch gets the final error `unproven_takeover` and exits. A handover that has not happened 30 s after the epoch was issued shows as `HOOK_HANDOVER_STALLED` in `peers doctor`. The codex bridge reports no agent pid yet ([#1355](https://github.com/prassanna-ravishankar/repowire/issues/1355)), so its pane-backed connects go through unproven and are logged as bridge connects.

### Recovery

Remaining ghosts are evicted by **lazy repair**: the next MCP tool call from any peer triggers `lazy_repair()` (at most once per 30 seconds), which checks runtime evidence and `last_seen`, and demotes connected pane peers after three consecutive honest `pane_alive=false` ping verdicts. There is no polling thread that does this — see [lazy repair](../concepts/lazy-repair.md).

A ws-hook *process* that outlives its agent exits on its own: it watches the recorded agent pid and, once the pane holds no agent, reports `agent_exited` and stops. A hook whose pane is gone stops too (`pane_gone`), even while the daemon is unreachable and whatever it knows of its agent pid. It also stops when the daemon answers its reconnect with `peer_retired`. When the id was closed by `stop` or `DELETE /peers/{name}`, that frame also carries `final: true`, and the OpenCode and Pi plugins stop reconnecting on it too. and a new SessionStart in the same pane replaces the previous hook through its pid file. There is no startup sweep of hook processes.

The `session-closed` tmux signal is **evidence-gated**: it offlines peers only after confirming the named session is genuinely gone from `tmux list-panes`, and even then spares any peer whose own pane is still live. A spurious `session-closed` (tmux resolves `#{session_name}` to the surviving session when a transient session exits) is ignored, so a short-lived spawned job finishing cannot mass-offline a populated circle.

If `repowire peers doctor <peer>` reports `HOOK_PEERID_MISMATCH`, the pane's
persisted ws-hook metadata still names an old peer identity. Run
`repowire peers rehook <peer> --apply`: for a verified local pane, rehook rewrites
the pane metadata to the registry peer id/display name, drops the stale birth
certificate, and starts a fresh ws-hook without killing the pane or agent.

A daemon restart does not recreate peers. Live agents return when their ws-hook
reconnects (it retries without limit and claims its persisted `peer_id`). An
agent whose hook also died stays off the mesh; find its pane with
`GET /panes/orphans` and adopt it with `repowire setup link`. See
[daemon restart](../concepts/peer-identity-lifecycle.md#daemon-restart).

If you need an immediate eviction:

```bash
repowire peers prune
```

Removes all peers whose `last_seen` exceeds `daemon.prune_max_age_hours` (default 24h). For a faster cleanup, call any MCP tool from another peer — the next routing call will run lazy repair.

## Stuck `busy` state

A peer shows `busy` long after the turn that triggered it has ended. The most common causes:

1. **The runtime's stop or idle event didn't fire.** The peer never marked itself `online` again. The next user prompt should reset it; if not, re-run `repowire setup` to rewrite the integration.
2. **Transport error.** The hook, bridge, plugin, or extension failed before reaching the status update. Check the runtime output and the `repowire daemon run` foreground output or user-service log.
3. **`turn_state=awaiting_input`.** The peer is mid-turn waiting on user input (a permission prompt, a `read -p`, an MCP tool that suspended). This is not stuck — it's correctly reporting state. Send input to unblock it.
4. **`turn_state=pending_first_turn`.** A spawn-seeded peer whose seed message never reached the agent. Re-send it with `send`.

Lazy repair also has a stale-state fallback for missed cancel/interrupt paths:
on the next normal routing or peer-list request, it resets peers that are still
`busy` with `turn_state=working` and have had no recent liveness progress for
longer than `daemon.stale_busy_timeout_seconds` (default 1800 seconds). It does
not touch `awaiting_input`, and it is not a guarantee that every backend emitted
a cancel event — it only reconciles stale daemon state without adding a polling
loop.

For Codex specifically, manual interrupt/Esc can abort the visible turn without
emitting a reliable `Stop`/cancel hook. In that case the daemon may continue to
show the peer as `busy` even though the TUI is ready for input again. This is a
known runtime-signal limitation, not a state Repowire should infer from timing
alone; lowering the stale-busy timeout too far can make long-running turns look
idle incorrectly. When Codex exposes a clean interrupt/cancel lifecycle event,
Repowire should use that instead of a heuristic.

## Why no polling

Repowire deliberately has no heartbeat or watchdog thread. State catches up on the next routing call. If a fully idle mesh is leaving you with stale state for too long, that's a sign you should reach for `repowire peers prune` rather than ask repowire to poll.
