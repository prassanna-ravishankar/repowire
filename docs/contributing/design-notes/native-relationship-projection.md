# Native relationship projection model

This Kit-only slice preserves optional provenance already returned by the
canonical peers read: source, parent peer ID, ephemeral/input-unavailable reason,
and runtime-session metadata. Older daemon payloads retain nil defaults.

`NativeRelationships.project` consumes one already-accepted owner-local inventory
and the caller's captured account/config connection epoch, machine route and
selected canonical peer/runtime/source/backend. It rejects scope or anchor drift.
Only complete inventories can prove unique same-source Codex parent links; the
supplied parent peer ID must agree. Names, paths, circles and Task text never
establish identity. Duplicate IDs, missing parents and cycles do not form links.
Children remain read-only recorded provenance, including offline or nonaddressable
rows. A 32-row display limit reports omitted count; unresolved candidates and
incomplete inventories cannot prove a complete/empty child set.

The model does not authenticate its input inventory, perform network requests,
replace the canonical peers decoder/store, establish active runtime binding or
grant navigation/control authority. Native integration must accept the response
under the same epoch/route before projection and recheck scope after awaiting.
Existing About inspection is the intended presentation boundary; this change
adds no screen or fetch. Mesh delegation is a distinct source-owned wire family
and is not derived from these parent links.

Focused synthetic fixtures cover canonical decoding/backward compatibility,
exact anchors, owner/epoch mismatch, incomplete inventories, duplicate native
IDs, wrong source/supplied IDs, cycles, offline/nonaddressable children and caps.
They are not provider or on-device execution evidence.
