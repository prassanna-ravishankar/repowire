# Codex activity subscription boundary

The command normalizer supports initialized app-server versions exactly 0.172.0
and 0.174.0. Compatibility is separate from notification coverage. An enabled
profile and zero retained observations do not prove that no commands ran.

For official `rust-v0.174.0`, peeled source
`2d42293d1d32079068f1e4ed8aa70fdbf146ec01`, initialization records a live
connection but does not subscribe it to existing loaded threads. The bridge
currently lists/reads those threads; these public reads do not subscribe either.
The thread-scoped sender discards notifications when its subscription set is
empty. This is a concrete startup coverage limitation, not proof that every
previous zero-observation window had this cause.

Pinned upstream anchors (paths relative to `codex-rs/app-server/src`):

- `thread_state.rs`: `connection_initialized`, `subscribed_connection_ids`,
  `subscribe_and_install_listener`.
- `thread_processor.rs`: `thread_read`, `thread_loaded_list_response_inner`,
  `thread_read_response_inner`, `thread_resume_inner`, `resume_running_thread`.
- `thread_lifecycle.rs`: `ensure_conversation_listener`, `start_listener` and
  the event loop selecting subscribed connections.
- `outgoing_message.rs`: `ThreadScopedOutgoingMessageSender::send_server_notification`
  returns before sending when connection IDs are empty.
- `lib.rs`: newly-created threads attach initialized clients except the
  message-board client. This is distinct from attaching existing threads.

No public observer-only subscribe operation was found in that version's request
schema. Public `thread/resume` attaches, but is not passive: even the running
path changes app-server client attribution and handles pending resume goal state.
If a listed thread disappears before resume, the cold path can start a thread.
There is no atomic loaded-only parameter. `excludeTurns` limits response history;
it does not remove these effects. Production must not resume automatically just
for telemetry. No live resume was used in this investigation.

`activity_roundtrip_test.go` now withholds fake item notifications before a
TEST-ONLY supported resume. The attached phase still exercises actual bridge,
hub admission, SQLite, owner GET/SSE and anonymous relay filtering. The separate
subscription fixture checks new-thread autoattachment, exact thread identity,
connection reset/resubscription, attribution and the loaded-to-gone cold-load
race. These are source-derived fake semantics, not execution of upstream Rust,
recorded provider notifications, or installed-runtime certification. Existing
retention/restart/backpressure tests remain complementary.

Smallest supported paths toward broader coverage:

1. Newly-created threads can provide narrow live coverage on an already
   initialized normal connection. Existing-thread and reconnect coverage remain
   incomplete; this must not be presented as whole-session coverage.
2. Check a newer official app-server contract for an observer-only attach with
   explicit ownership and reconnect semantics. Do not infer support from a
   method name or widen version gates speculatively.
3. If absent, propose an additive upstream observer attach: exact thread ID,
   atomic loaded-only refusal, no runtime start/config/client attribution/goal
   mutation, and connection-scoped subscription lifetime. This is a proposed
   contract, not an available private RPC.
4. An explicit session resume belongs to a deliberate session-control flow with
   disclosed effects. Retained-history inspection is a separate labeled read
   feature requiring its own capture/privacy/retention policy; it cannot supply
   fictional live start events.

This test-only correction changes neither runtime capture nor native delivery.
