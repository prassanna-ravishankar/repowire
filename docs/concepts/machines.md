# Machines

A machine is where agents run: a daemon connected to the relay. An agent's
address names it as `name@machine`. Circles are separate. A circle is the
team, and a shared circle spans machines. A machine is where each agent in
it runs. Design: [rfcs/machines.md](https://github.com/prassanna-ravishankar/repowire/blob/main/rfcs/machines.md).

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

## Home

One human has one inbox. The **home machine** is the machine whose inbox is
the human's. The hosted dashboard and the iOS app reach home when they don't
name a machine.

- Home is the first machine with an inbox to connect.
- It stays home through restarts, reconnects and a rename of its host.
- It never moves to another machine by itself. While home is offline, a
  request that names no machine gets `home_offline`, with when home was last
  seen and the machines that are online. The relay never sends it to
  another machine's inbox instead.
- Move it on purpose:

  ```bash
  repowire machines home MACHINE_ID
  ```

- With the relay off, the daemon is its own home.

Home is the one thing the relay stores about machines. It sits next to share
links in the relay's state database ([relay](../operate/relay.md)).

## Reaching a machine through the relay

A request through the relay can name its machine with the
`X-Repowire-Machine` header or a `machine` query parameter. The parameter
exists because the browser's `EventSource` streams cannot send headers. If
both are sent, the header wins. An offline machine answers
`machine_offline`. A share link always goes to the machine that made it.

## Related

- [Peers and circles](peers-and-circles.md#circles-across-machines): which circles span machines.
- [Human inbox](human-inbox.md): the one inbox every surface renders.
