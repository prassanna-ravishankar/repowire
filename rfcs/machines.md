# Machines

Status: draft for review (orchestrator and repowire-3), then Prass decides.
Phase 1 ships in v0.22.0. Builds on `rfcs/cross-machine-circles.md`, and
folds in #798 (the human front door across machines).

## Problem

A machine exists only as the `@machine` part of an address. The relay
knows a machine only as a live connection with a `daemon_id` and a connect
time (`GET /api/v1/daemons`, the `machine_list` frame, relay MCP
`list_machines`). Nothing says what a machine can run or do, so every
surface guesses.

Three concrete gaps:

- **The tunnel picks a daemon at random.** The relay's cookie tunnel takes
  `anyDaemon`, a map iteration (`relayserver/server.go:281`). So with two
  machines, the hosted dashboard and the iOS app reach either one.
- **The human can't reach another machine.** `POST /conversation` refuses
  `name@machine` (`hub/routes_conversation_write.go:429`).
- **No surface can show where an agent runs**, or offer to spawn there.

## Decision

A machine is a registry entry: one descriptor per connected machine, held
per owner by the relay.

- **Circle** is the team. It is logical and per owner, a shared circle
  spans machines, and the reserved names stay local.
- **Machine** is where an agent runs. It is a property of each agent
  (`name@machine`) and a row in the registry, never a grouping.

A circle can span several machines, and a machine can run several circles.

**One human, one inbox: the home machine.** Each owner has one home
machine, and its inbox is the human's inbox. Agents on any machine address
plain `human`, and the message routes to home. The human's surfaces attach
to home: the tunnel default, iOS, and the Telegram and Slack bots. The
inboxes on other daemons are not used for the human.

## Descriptor

| Field | Meaning |
| --- | --- |
| `id` | The address part of `name@machine`: today's `daemon_id`, which defaults to the hostname. It is the only name. A separate label could disagree with it (the `display_name` versus `peer_id` lesson). `managed` is reserved. |
| `owner` | The relay key's user id. The relay supplies it; a machine never states its own owner. |
| `kind` | `daemon`, later also `managed`. A daemon on a cloud VM is still a `daemon`. |
| `backends` | The backends it can spawn: the keys of the daemon's `spawn.commands`. |
| `capabilities` | Flags: `spawn`, `inbox`, `push`, `schedules`, `conversation`. Same shape as the `/conversations` capabilities. |
| `version`, `schema` | `cli.Version` and `state.SchemaVersion`, as `/health` reports them. |
| `home` | True on the owner's home machine. Set by the relay, never by the machine. |
| `connected_at` | From the relay. The registry lists online machines only. |

Capabilities are advice for surfaces. The machine still enforces each
request, so a stale descriptor can only produce a refusal.

## Who owns it

- **The machine advertises it.** A daemon sends a `machine_hello` frame
  right after connecting, and again when its config changes.
- **The relay holds it, in memory.** The descriptor is attached to the live
  connection the relay already keeps, and dropped on disconnect.
- **Home is the relay's one stored value.** It is an owner setting kept in
  the relay's existing state database, next to share links. It defaults to
  the first machine with `inbox` that connects, and is then pinned, so a
  reconnect or a laptop restart never moves it. The human changes it on
  purpose (`PUT /api/v1/machines/home`). The relay stores nothing else
  about machines.
- **One read API.** The relay serves `GET /api/v1/machines`, and
  `/api/v1/daemons` stays as an alias for one release. The daemon serves
  `GET /machines`: its own descriptor plus the relay's list, or itself alone
  when the relay is off. The `machine_list` answer and relay MCP
  `list_machines` return the same rows.

## Phase 1 (v0.22.0, daemons only)

1. **Descriptor and registry.** The `machine_hello` frame, the relay
   registry, `GET /api/v1/machines` and `GET /machines`.
2. **Tunnel targeting.** The relay tunnel takes `X-Repowire-Machine: <id>`
   and routes to that machine, answering 404 if it is offline. Without the
   header it routes to the home machine, so the choice is stable, not
   random. Surfaces send the header for the machine they show.
3. **Spawn by machine and backend.** A surface lists the machines with
   `spawn`, and that machine's `backends`. It calls that machine's existing
   `POST /spawn` through the tunnel with the header. This adds no new
   cross-machine protocol. Agent-initiated remote spawn is Phase 2.
4. **The human front door (#798).**
   - `POST /conversation` with `to: name@machine` opens a cross-machine ask
     through `remote_outbound`. Its reply and outbound state land in the
     sending daemon's conversation like a local send's.
   - On the target, a principal with role `human` from a same-owner machine
     is not held to circles; it is the owner. Agents still never bypass
     circles remotely.
   - An agent on a machine that is not home addresses plain `human`. Its
     daemon sends the ask to home as a cross-machine ask, where it lands in
     Needs you and settles back through `/remote/settled`. If home is
     offline, the ask fails at once with `machine offline`, as any remote
     ask does. There is no `human@machine` address.
   - **Trust.** The `human` principal from another machine is vouched for by
     its daemon, under the owner trust model of
     `rfcs/cross-machine-circles.md`. Any holder of the owner's key can
     connect a daemon and claim it. This is accepted because all of an
     owner's daemons are equally trusted. The guard: the relay carries
     `machine_request` only between daemons on the same owner key, never
     across owners. The target also accepts `human` only from such a
     request.
5. **Surfaces.**

   | Surface | Shows |
   | --- | --- |
   | Web | A Machines list. Agents rows grouped by circle, with each row's machine, or grouped by machine. The info sheet shows machine, kind and version. Spawn picks machine, then backend. |
   | iOS | The same rows, info sheet and spawn picker, through the tunnel header. |
   | CLI | `repowire machines`, and a MACHINE column in `repowire peer list`. |
   | MCP | `list_machines` (daemon and relay) returns descriptors. `list_peers` rows keep `name@machine`. |
   | Telegram, Slack | No new commands. They are the Direct view, and sends to `name@machine` work through the conversation route. They run on home. |

   Agents rows for other machines come from each machine's `/peers`
   through the tunnel, which is how a relay surface reads a machine today.
6. **The reserved-circle note** (below), in the docs, in the `list_peers`
   header and as an Agents badge.

## Circle `1` and reserved circles

The live mesh runs in circle `1`, an unnamed tmux session. All-digit names
are reserved, so `1` is local only. As a result:

- agents in `1` on two laptops can't see each other;
- they can't reach managed agents, which default to the shared circle
  `managed`.

A new user's first circle is also a numbered session, so they get no
cross-machine mesh until they name it (`tmux new -s team`).

**Recommendation: keep the default.** A tmux session number is assigned per
machine and means nothing across machines, so sharing `1` would merge
unrelated sessions. Instead:

- mark reserved circles "local only" wherever circles show;
- have `repowire setup` suggest naming the session when the relay is
  enabled;
- leave it to the operator to move the live mesh to a named circle on
  purpose, since renaming a session re-registers its agents.

The human front door (item 4) does not depend on circles, so the human
reaches agents in `1` on any machine either way.

## Phase 2

- Managed as `kind: managed`. The relay builds its descriptor from the
  Worker configuration: backend `pi`, `spawn`, and no `inbox`. Its agents
  reach the human through home, like any machine's.
- Agent-initiated remote spawn (`spawn_peer` with `machine`), as
  `/remote/spawn` under the owner trust model.
- `daemon.machine_id`, to rename a machine without renaming the host.
- Offline machines and "last seen". These would make the relay store more,
  so they are out unless a surface needs them.

## Migration

- Addresses don't change, and `daemon_id` is the machine `id`.
- A daemon without `machine_hello` (an older version) is listed with
  `kind: daemon` and empty backends and capabilities. Surfaces treat it as
  they treat every machine today.
- A tunnel request without the header keeps working, now on home.
- Home is pinned on first connect after the upgrade, to the first machine
  with `inbox`. An owner with one machine sees no change.

## Slices and owners

| PR | Contents | Lane |
| --- | --- | --- |
| 1 | `machine_hello`, relay registry, home (pin, `PUT`, tunnel default), `GET /api/v1/machines`, tunnel header, `GET /machines` | repowire-3 (daemon, relay) |
| 2 | `/conversation` to `name@machine`, human principal across machines, plain `human` routed to home, update `rfcs/cross-machine-circles.md` | repowire-3 (daemon) |
| 3 | CLI `repowire machines`, MACHINE column, MCP `list_machines` | repowire-3 |
| 4 | Web: Machines list, machine per row and grouping, info sheet, spawn picker, local-only badge | repowire-web-consistency-43 |
| 5 | iOS: the same, with the tunnel header | repowire-feat-mobile-5c |
| 6 | This RFC, the docs (`peers-and-circles.md`, reserved circles), and keeping the Managed fit in #517 | repowire.managed-machine |

PR 1 comes first. PR 2 can run alongside it. PRs 3 to 5 need PR 1's API.
