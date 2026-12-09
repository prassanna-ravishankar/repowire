# Antigravity (agy)

!!! warning "Experimental"
    agy support is new and opt-in. Its behavior may change between patch releases.

Repowire runs agy itself, over the Agent Client Protocol (ACP). **An agy peer has no tmux pane for delivery.** The daemon starts `agy acp` as its own child process, and every message, permission request and turn travels over that process's stdio. tmux plays no part: not for delivery, and not for placement.

## Enable it

1. Install agy and sign in once in a terminal. The daemon never starts a sign-in. A spawn that needs one fails with `sign_in_required` (HTTP 409); sign in, then spawn again.
2. Add the command to `~/.repowire/config.yaml`. `repowire setup` does not add it for you:

    ```yaml
    daemon:
      spawn:
        allowed_paths:
          - ~/projects
        commands:
          antigravity: agy
    ```

    Repowire inserts `acp` after the program, so `agy --flag` runs `agy acp --flag`. Profile args are appended the same way.

    Plain `agy` is the safe choice: every tool call agy wants to make becomes a question for the human (see Permissions below). To let spawned agy peers act without asking, as the usual Claude Code and Codex lines do, configure the bypass flag:

    ```yaml
    antigravity: agy --dangerously-skip-permissions
    ```

    That runs `agy acp --dangerously-skip-permissions`. agy then approves every tool call itself and sends Repowire no permission requests.

3. Spawn it like any backend: the MCP `spawn` tool, the dashboard, or `POST /spawn` with `"backend": "antigravity"`. The opening message is its first prompt.

## How it works

- **Spawn.** The daemon starts `agy acp` in the project directory, then opens a session whose MCP server is `repowire mcp` with `REPOWIRE_BACKEND=antigravity`. It registers the peer at once, so the spawn answers `registered` rather than waiting for a hook. The allowed paths, circle and spawn environment apply as for any spawn.
- **Identity.** The daemon issues the peer's birth certificate, bound to the agy process id. The MCP shim is a child of that process and finds the certificate by its parent pid. At the start of a turn, the daemon issues a fresh certificate once the current one is past half its 24-hour life.
- **Delivery.** A message becomes the peer's next prompt. It is accepted as soon as it is queued (`acp prompt queued`) and runs when the current turn ends; it never interrupts a turn. The queue holds 64 messages; past that, a delivery is rejected and the sender is told.
- **Status and chat.** The peer is busy while a prompt runs and online when it ends. The prompt and the reply, with the names of the tools it called, appear on the dashboard as chat turns.
- **Permissions.** Without `--dangerously-skip-permissions`, agy asks before every tool call, including Repowire's own tools. Each request becomes a blocking `tool_permission` question for the human (dashboard, Telegram or Slack). It offers agy's own options plus **Allow for this session**. That choice allows the call once on agy's side (never agy's own "always"). It also records an approval grant, so later requests for the same tool in the session are allowed without asking. Only the human can grant a session; from anyone else it allows once. Grants are listed and revoked through `/peers/{name}/approval-grants`. With no answer within 45 seconds, agy gets its reject option. If agy cancels the turn, the question is withdrawn.
- **Open asks.** A turn that ends with asks still open gets one reminder prompt, as Claude's Stop hook gives.

## Lifecycle

- **Kill** stops the process group: SIGTERM, then SIGKILL after 5 seconds.
- **An agy process that exits on its own** takes the peer offline (`acp_exited`). The peer can be reclaimed.
- **Stopping the daemon** stops every agy peer and takes it offline. If the daemon dies without stopping, agy exits too, because its stdin closes. Either way the peer is not resumed when the daemon starts again; spawn it again.
- **Restart is refused.** Restart is a pane operation. Kill the peer and spawn it again.

## Trust

- agy over ACP does not ask whether to trust a folder, as its terminal UI does. `daemon.spawn.allowed_paths` is the gate.
- Any process agy starts (another MCP server, a tool) is also a child of the agy process and could present the peer's certificate. Claude Code and Codex peers have the same boundary.

## Verify

```bash
repowire peers list
```

After a spawn, an `antigravity` peer is listed with no pane, and the dashboard shows its first turn. If the spawn fails with `acp_start_failed`, the hint carries agy's own error.

## Related

- [Agent backends](../../concepts/agent-backends.md)
- [Transports](../../operate/transports.md#acp-transport)
- [Spawning](spawning.md)
