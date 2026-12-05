# Recorded mesh handling read

This Kit slice extends the existing canonical AskThread envelope from
GET /wire/threads/{correlationID}. It does not introduce a second decoder/store,
new daemon schema, capture stream or assignment reducer. Existing status-only
fixtures/older responses remain readable; without exact returned ID and kind ask,
they cannot produce a Handling projection.

The projection uses the daemon's from/holder/via/stages snapshot. Failed or undone
handoffs do not append a client-invented handler. Holder means recorded handler,
not executing agent or independently proved responder. Missing/unknown/private
parties remain explicit; names never create IDs, live links or actions. Protected
flags remain source facts. Stage order is preserved, capped at 256 displayed rows;
missing/invalid-order/capped stages are limited. This is retained snapshot truth,
not proof of a complete session or live assignment generation.

The caller captures its existing authenticated account/config connection epoch,
owner-machine route, source peer/item and exact correlation ID before awaiting.
Accept only the same scope after awaiting, then replace the entire snapshot.
Context/auth loss (401 or403) clears protected data and request/cache state;
404 clears the dead read; a transient failure may retain only named stale data
within the same scope. This pure slice stores no cache or epoch counter itself.

The existing RelayAPI.thread now uses a narrow bounded reader: 512KiB actual
application accumulation before JSON decode, including chunked/no-length bodies;
oversize is an error, never empty. It preserves configured credentials and machine
routing, rejects redirects and uses a 30-second cancellation/resource deadline.
A bounded 4KiB error envelope goes through the existing auth/offline classifier.
Only HTTPS or loopback HTTP with no custom session delegate is supported by this
security-preserving reader. Unsafe path syntax/source IDs are refused instead of
locally reconstructing h-aliases. A new machine overload defaults to the existing
home call for old MeshService conformers and refuses unsupported remote routing;
RelayAPI explicitly routes that overload. BoundAttachments transport is unchanged.

Native About/source-attached Handling-this presentation remains integration-owned.
There are no AppModel, View, FixtureMesh, action, fetch-on-timer or new navigation
changes here. Explicit expansion should issue one scoped read, not prefetch every
message. Nine synthetic model/URLProtocol fixtures cover status-only compatibility,
historical parties, protected flags, failed stages/caps, exact scope/correlation,
auth/machine routing, chunked overflow, cancellation and credential-safe redirects.
They are not native rendering, live mesh or provider execution evidence.
