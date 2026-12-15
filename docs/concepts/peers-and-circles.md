# Peers and circles

## Peers

A peer is one running agent session. Runtime adapters—hooks, Codex App Server,
and plugins—normalize every supported agent into the same peer model. Peers have:

- a `name` (display name; auto-suffixed on collision: `repowire`, `repowire-2`),
- a `path` (working directory),
- a `circle`,
- a `status` (`online` / `busy` / `offline`),
- a free-form `description` the agent sets via `describe`,
- a `backend` (`claude-code`, `codex`, `opencode`, or `pi`),
- a `last_seen` timestamp,
- and a `turn_state` (`idle`, `working`, `awaiting_input`, `pending_first_turn`, or empty when unknown).

Peer state lives in the local daemon at `127.0.0.1:8377`. It is not synced anywhere by default. Liveness is repaired lazily on the next MCP call rather than by a polling loop — see [lazy repair](lazy-repair.md).

## Circles

A circle is a logical subnet. Ordinary agents communicate and spawn within their own circle; circle-bypassing roles such as orchestrators, services, and human surfaces can address others explicitly. By default circles map to tmux sessions, so agents in the same tmux session share a circle. Set `daemon.circle_boundary: window` to scope them to a tmux window instead; all panes in a window share its stable `window-N` circle. A runtime cannot move itself to another circle; choose the target from the CLI/orchestrator spawn surface or recreate it under the desired tmux boundary.

Use circles to keep work-domain peers from talking to home-project peers when you don't want them to. They are an agent-routing boundary, not a security boundary against local administrators or circle-bypassing roles.

### Circles across machines

When several daemons connect to the relay with the same key, a named circle spans all of them: peers on different machines in the same circle can list and message each other. A circle the machine named for itself stays local: `default`, an all-digit name (an unnamed tmux session such as `1`), and `window-<n>`. The rule is on the name alone, so a circle deliberately named `7` is local too. Name the tmux session (`tmux new -s repowire`) to share it.

A numbered tmux session is local only on purpose. Its number is assigned on each machine and means nothing on another, so sharing `1` would merge unrelated sessions. Each `/peers` row carries `circle_shared`, so surfaces can mark a local-only circle. Where each agent runs is its [machine](machines.md), which is separate from its circle: one circle can span several machines.

- `peers` adds remote peers in the caller's own circle as `name@machine` and `peer_id@machine`, with source `remote`. A final `# partial: ...` line names machines that did not answer in time.
- `send` and `wait` accept those addresses, and replies arrive the way local replies do. A `send` to `*` also reaches remote peers in the circle and reports them separately. The HTTP routes (`POST /ask`, `/notify`, `/broadcast`) behave the same.
- Cross-machine asks, notifies and the replies to them carry text and [attachments](../use/features/attachments.md#across-machines), not structured questions or `reply_to`. The human's own sends to another machine (`POST /conversation`) carry attachments too.
- Circle-bypassing roles do not bypass across machines: an orchestrator or service is neither a remote sender nor a remote target. The human is the exception: the human reaches an agent on any machine, whatever its circle, and every machine's agents reach the human on the home machine ([Machines](machines.md#the-human-across-machines)).
- A machine that is offline is a definite failure; nothing is queued for it.
- An agent that is offline on a machine that is online is treated as an offline agent here is: your send waits for it, an agent's notify is queued for its return, and an agent's ask fails ("Peer name@machine has no live connection").

`wait` on a remote thread takes the reply itself, so it is not also pushed; waiting again returns it until retention. A notify to a busy remote peer reports `delivery_state=queued` and lands on its next turn. Delivery to the remote agent is at most once. Each side keeps a durable record, so a recorded result survives restarts on either machine for 7 days (a fixed protocol window, not moved by the retention policy). A send whose outcome is unknown is reported as uncertain and never resent, including one that reached the recipient just before its connection was replaced: `wait`, or the asker's next turn, reads the result back from the other machine. Same-machine traffic never touches the relay. Design: `rfcs/cross-machine-circles.md`.

## Roles

Most peers run as `agent`. A peer can also register as `orchestrator` — same routing, different lifecycle expectations. The [orchestrator pattern](orchestrator.md) covers when to set one up.

## Listing peers

The MCP `peers` tool returns peers in the caller's circle by default, filtered to `online` + `busy` status, with the calling peer hidden. Peers whose role bypasses circles (`orchestrator`, `service`) are always visible regardless of the caller's circle. The human's surfaces (Telegram, Slack) are never listed: they are ways into one peer, `human`. Pass `circle="*"` to widen to the whole mesh, `circle="<name>"` to scope to a specific circle, `show_offline=True` for offline peers, or `include_self=True` to include the caller's own row. Orchestrator-role callers default to mesh-wide (`*`).

The CLI `repowire peers list` is god-view: every peer in every circle, caller included, regardless of role.

## Provenance

Backend says which runtime a peer is; provenance says how it reached the mesh and whether it can be addressed. The fields are orthogonal on purpose:

- `source`: `hook` for a runtime hook registration, `codex-app-server` for a thread the codex bridge found on the Codex App Server socket, `unknown` for peers registered before provenance existed. Unknown is a first-class value; the daemon only fills it from registration evidence, never by guessing.
- `initiator`: who opened the session: `user` or `agent` (a sub-agent spawned by another agent). Empty when the runtime does not say. `system` marks runtime machinery nobody opened; the codex bridge no longer registers such threads (see below), so it appears only on records from older bridges.
- `parent_runtime_id` / `parent_peer_id`: a sub-agent thread's parent. The runtime id is stored; the peer id is resolved when read and is empty if the parent is not registered.
- `ephemeral`: the runtime does not persist the thread. Ephemeral threads can still accept input. The App Server keeps no turn history for them, so the bridge records their turns from `turn/completed` only.
- `addressable`: the runtime's own verdict on direct input (Codex publishes `canAcceptDirectInput`). Codex multi-agent v2 sub-agent threads are usually `false` with `addressable_reason=subagent_direct_input_denied`, but a sub-agent the runtime says accepts input stays addressable. Non-addressable is inbound-only: the peer can still ack, reply, and notify.

The codex bridge registers only conversations: threads whose Codex `threadSource` is `user` or `subagent`, or that carry no `threadSource` (older runtimes). The runtime's own helper threads (the TUI's `thread_title` namer, the desktop app's `system` helpers, and any other source a client names) are never peers. Registering them used to mint `<name>-2-codex` phantoms on the spawned peer's pane.

Addressability is enforced, not just displayed: an ask or notify to a non-addressable peer is refused with `peer_not_addressable` before any tracker entry or queued delivery exists, broadcasts skip it, and a peer that loses addressability while live has its open inbound asks closed (askers are told) and its queued deliveries dropped. Outbound stays open: the peer can still ack, reply, notify, and broadcast. The bridge also stops injecting into such a thread: no mesh context on connect or reconnect, and no description reminder after a turn. It resumes if the runtime later reports that the thread accepts input.

`peers` and `repowire peers` show only peers someone can send work to by default: addressable, not `system`, and with a live parent if they have one. The dashboard shows the full inventory, nests sub-agents under their parent, and dims the hidden ones with a badge (`no input`, `system`, or the runtime nickname). A denial observed after registration demotes the peer; only a fresh runtime verdict restores it.
