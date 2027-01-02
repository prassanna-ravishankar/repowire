# Machines

A machine is where agents run: a daemon connected to the relay. An agent's
address names it as `name@machine`. A message header writes the sender as
`@name@machine` (`@name` for an agent on the same machine), and that form,
copied as a target, reaches the same agent.
Circles are separate. A circle is the
team, and a shared circle spans machines. A machine is where each agent in
it runs. Design: [rfcs/machines.md](https://github.com/prassanna-ravishankar/repowire/blob/main/rfcs/machines.md).

![Two agents in the release circle exchange a question and reply through the relay.](../assets/shared-circle.svg)

## The registry

Each daemon describes itself to the relay every time it connects:

- its id, the `@machine` part of an address, which is the hostname;
- its kind (`daemon`);
- the backends it can spawn, which are the keys of `spawn.commands`;
- its capabilities, such as `spawn`, `inbox`, `push`, `schedules`,
  `conversation` and `remote`;
- its version and schema.

The relay keeps these in memory while the machine is connected and drops
them when it disconnects. Only online machines are listed.

```bash
repowire machines            # the owner's online machines
repowire machines --json
```

Surfaces read the same list from `GET /machines` on the daemon or
`GET /api/v1/machines` on the relay ([HTTP API](../reference/http-api.md#machines)).
With the relay off, a daemon lists only itself.

Each id belongs to one machine. A second install that connects with a
connected machine's id is refused with `machine_id_taken`. Rename one of the
hosts to fix it.

Home is its id and its install, so the same holds for home while it is
offline: another install with home's id is refused with `machine_id_taken`,
and home and its requests stay where they are. When that install is the
same machine reinstalled (a wiped `~/.repowire` gives it a new install), run
`repowire machines home MACHINE_ID` on it, naming itself. That goes over
HTTP, not the refused connection, and the daemon's next reconnect (within
30 seconds) is home coming back. The old install, if it ever returns, is
then the one refused.

## Home

One human has one inbox. The **home machine** is the machine whose inbox is
the human's. The hosted dashboard and the iOS app reach home when they don't
name a machine.

- Home is the first machine with an inbox to connect.
- It stays home through restarts, reconnects and a rename of its host.
- It never moves to another machine by itself. While home is offline, a
  request that names no machine gets `home_offline`, with when home was last
  seen and the machines that are online. The relay never sends it to
  another machine's inbox instead. Every human surface says it in one
  sentence: "Your home machine, X, is offline (last seen <relative>).
  Your inbox and messages wait there until it is back." `repowire
  machines` then prints the way to move it on its own line.
- Move it on purpose:

  ```bash
  repowire machines home MACHINE_ID
  ```

- With the relay off, the daemon is its own home.

Home is the one thing the relay stores about machines. It sits next to share
links in the relay's state database ([relay](../operate/relay.md)).

## The human across machines

The human is one person with one inbox, on home. Circles still bound agents,
but not the human.

- **The human to an agent.** A send to `name@machine` (or
  `peer_id@machine`) from any of the human's surfaces reaches that agent,
  whatever its circle. It is mail, as a local send is: the agent hears it
  from `@human` and holds no ask. Its reply comes back to the human's
  conversation under the send. Only text crosses. The send reads `read`
  once the agent has it, as a local send does: at once when it was pushed
  into the agent's context, or when an agent that pulls its mail reads it.
- **An agent to the human.** An agent on a machine that is not home that
  asks or notifies plain `human` reaches home's inbox (Needs you). The
  human's reply there reaches the agent, and threads and `in_reply_to` work
  as they do locally. There is no `human@machine` address.
- **Where plain `human` goes.** With the relay off, or before the relay has
  said which machine is home, it is this machine's inbox, as before. On home
  it is the local inbox. Anywhere else it is home.
- **Home offline.** An agent's ask or note to `human` fails at once with
  503 `{error: "home_offline", home_id, home_seen_at}` and the detail "Home
  machine X is offline (last seen T). Your message was not sent; send it
  again when home is back." Nothing is queued.
- **Forward and delegate.** Forwarding an item to an agent on another
  machine sends it on, quoted, as a new message from the human. An open
  text ask you hold, or an agent holds, is handed there instead: the answer
  goes back to its asker. While it is held there, it closes when answered
  there, or when it is pulled back from here (#1145): its asker withdraws
  it, or an orchestrator cancels or reassigns it. The machine holding it
  closes it first and tells its holder there. Only then does it close or
  move here. If that machine answered first, the answer stands and reaches
  the asker. A machine from before this release can't let an ask go, and
  the refusal says so. If the other machine can't be reached, the ask stays
  held there and the refusal says why. An ask with attachments or a question
  goes as a copy and stays yours ("Copy sent to @x; still yours to
  answer"). An ask from an agent on another machine can be handed to an
  agent here the same way, and a chain of hand-offs settles back to the
  first asker.
- **Attachments on a note to the human** go home with it: each file is
  uploaded to home's store first, and the human's item there names home's
  copies ([attachments across machines](../use/features/attachments.md#across-machines)).
  If home runs a version that can't take them, or a file isn't an upload
  in this machine's store, the note stays in this machine's inbox and the
  sender gets a `warning` ("note and attachments kept on beta, not sent
  home: …, so the human may not see them"). A file that does not reach a
  home that takes them fails the note, in neither inbox.
- **Broadcasts** do not carry the human across machines. An agent's
  broadcast reaches its own shared circle only.

A cross-machine send whose outcome is not known yet is accepted with a
`warning`. It was recorded and may have landed, so a retry under the same
idempotency key returns it instead of sending again, and the human's next
read of the inbox or conversation settles it.
A held ask the human forwards to another machine is the same: if the
agent's connection ended before it confirmed, the ask stays forwarded, is
not sent again, and the response carries a `warning` not to forward it again.
During an upgrade, a sending daemon from before this release cannot read
that caveat. The receiving daemon answers it `502` instead, which an older
sender already treats as an unknown outcome: it warns, does not resend, and
settles the ask when it next reads it back.

Trust: another machine's daemon vouches for the human it sends as, under the
owner trust model of cross-machine circles. The relay carries these requests
only between machines on the same owner key.

## Reaching a machine through the relay

A request through the relay can name its machine with the
`X-Repowire-Machine` header or a `machine` query parameter. The parameter
exists because the browser's `EventSource` streams cannot send headers. If
both are sent, the header wins. An offline machine answers
`machine_offline`. A share link always goes to the machine that made it.

## Related

- [Peers and circles](peers-and-circles.md#circles-across-machines): which circles span machines.
- [Human inbox](human-inbox.md): the one inbox every surface renders.
- [HTTP API](../reference/http-api.md#machines): `POST /conversation` across machines and `home_offline`.
