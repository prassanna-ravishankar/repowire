# Concepts

The mental model behind Repowire. Read once, refer rarely.

- [Peers and circles](peers-and-circles.md) — what a peer is and how circles scope routing.
- [Machines](machines.md): where agents run, the registry, and the home machine whose inbox is the human's.
- [Sessions](sessions.md) — durable work context versus live runtime executors.
- [Agent backends](agent-backends.md) — Claude Code, Codex, OpenCode, Pi, and backend identity.
- [Bridges](bridges.md) — runtime-side adapters from native session APIs into the mesh.
- [Transports](transports.md) — hooks, plugins, channel, relay, and why routing stays transport-neutral.
- [Message types](message-types.md) — mail: `send`, `reply`, `forward`, `wait`.
- [Jobs and schedules](jobs-and-schedules.md) — delayed messages, recurring work, and durable jobs.
- [Personas](personas.md) — SOUL.md identity files for orchestrator and persona sessions.
- [Lazy repair](lazy-repair.md) — why repowire has no polling loops.
- [Control surfaces](control-surfaces.md) — dashboard, Telegram, Slack as peers.
- [Human inbox](human-inbox.md) — the human as one peer with a durable inbox that every surface renders.
- [Orchestrator pattern](orchestrator.md) — a peer whose job is coordinating other peers.
- [Peer identity lifecycle](peer-identity-lifecycle.md) — registration, reconnect, stale fields, and routing observability.
- [Session-native roadmap](session-native-roadmap.md) — where the v0.14 architecture train is headed.
