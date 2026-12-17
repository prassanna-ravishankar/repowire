# Relay

## What it runs

The relay is the optional hosted or self-hosted bridge for remote dashboard and remote MCP access to a local daemon. Local daemons connect outbound over WSS; the relay tunnels dashboard HTTP/SSE calls and relay MCP requests to the daemon. Between an owner's daemons it carries one thing: cross-machine requests (`machine_request` frames), which it re-issues to the target under its own request id, naming the sending machine. See [circles across machines](../concepts/peers-and-circles.md#circles-across-machines) and [multiple machines](../use/features/relay-access.md#multiple-machines).

### Long responses through the hosted relay

The hosted relay runs on Cloudflare (below) since 2026-12-17. On GKE, the
stage-1 rollback until the native relay switch, it sits behind a Google load
balancer, which ends any response still open after its backend timeout. The
chart sets that to an hour
(`relay.backendTimeoutSec`, through a `GCPBackendPolicy`); the default would be
30 seconds, which cut every event stream. A client reopens a closed stream with
`?since=<last event id>` and receives only what it missed. The daemon tunnel is
a WebSocket, where the timeout is an idle limit that its pings keep from firing.

### Deploying the hosted relay

A relay deploy restarts the relay, which briefly cuts every daemon's tunnel and
every phone or dashboard session, so it is done on purpose, with notice. Since
the stage-1 cutover (2026-12-17) the hosted relay is the Go relay in a Cloudflare
Container (`deploy/cloudflare/`, `wrangler deploy --env production`), described
under "On Cloudflare" below. Its Worker also serves the dashboard's static files
(built from `web/`), so a dashboard change ships with a Worker deploy.

> **GKE is the rollback only.** `.github/workflows/relay.yml` deploys the GKE
> relay. It runs only by hand, and it refuses while the GKE deployment is scaled
> to 0. The rules below apply only if a rollback brings GKE back; GKE's relay is
> retired after the native relay switch.

- **A push to `main`** deploys at once when it changes the relay server
  (`daemon-go/relayserver/**`), the entry file and Go dependencies
  (`daemon-go/main.go`, `go.mod`, `go.sum`), the hosted dashboard (`web/**`),
  the `Dockerfile` and `.dockerignore`, the chart, or the workflow.
- **The hosted dashboard is the relay's.** `repowire.io/dashboard` hands off to
  the relay, which serves the dashboard built into its image. `web.yml` deploys
  the landing site (`repowire-web`), not the dashboard you sign in to. A merge
  that touches `web/` therefore deploys the relay.
- **Everything else in the image** (the CLI, config and daemon packages) waits
  for the next deploy, which is one of:
  - a release tag (`v*`);
  - a manual run (`gh workflow run relay.yml`);
  - the daily run, scheduled for 04:00 UTC, which deploys only if the image's
    inputs changed since the commit that is live. GitHub may run a schedule
    hours late or skip it under load (on 2026-12-01 it ran at 22:11 UTC; on
    2026-12-02 it did not run), so treat it as a backstop, not a deadline.
- **Check what is served, not the run.** After a deploy, open the hosted
  dashboard and look for something only the new build has; a green run or a 200
  does not show which build is serving.
- **Every deploy:**
  - builds and deploys one commit;
  - runs one at a time;
  - refuses a commit older than the live one;
  - does nothing for the live commit, unless forced (`force` on a manual run).

Pull requests build the image in CI without deploying.

**On Cloudflare (`deploy/cloudflare/`), every Worker deploy cuts the tunnels.**
Durable Objects defer a code update for up to 300 seconds, then reset, which
closes every daemon's WebSocket (an EOF, not 1012). Daemons reconnect within
about 8 seconds. Give a Worker deploy the same notice as a relay restart. A
change to the relay image or its env also drains and restarts the relay
container; `RESTART_GENERATION` forces that, and `RELAY_HOLD=1` stops the relay
and answers 503 until it is unset.

`deploy/cloudflare/wrangler.jsonc` holds two Workers. A plain `wrangler deploy`
deploys the shadow (`repowire-relay-shadow`); `wrangler deploy --env production`
deploys the production relay (`repowire-relay`), with its own Durable Object
namespace, relay container, replica bucket (`repowire-relay`) and OAuth issuer
(`https://relay.repowire.io`). Secrets are set per Worker: add `--env production`
to each `wrangler secret put`. The config has no route: `relay.repowire.io/*`
is routed to the production Worker by a zone route in clusterkit's Terraform,
applied at the stage-1 cutover.

Two guards keep the production relay from starting without its data.
`REPLICA_URL` is committed with an `ACCOUNT_ID` placeholder and set with
`--var REPLICA_URL:<the replica>` at deploy; a Worker deployed without it
holds, answering 503 and starting no relay, and logs `relay held: REPLICA_URL
still holds the ACCOUNT_ID placeholder`. `REQUIRE_REPLICA=1` (committed for
production only) makes the relay stop at startup when its replica cannot be
restored, rather than start on an empty database; the first boot on an empty
replica passes `--var REQUIRE_REPLICA:0` once. A relay that stops before it is
ready, for that or any reason, is started again on a later request after a
backoff of 5 seconds, doubling to at most 5 minutes, with 503 and
`Retry-After` meanwhile. The backoff is kept in the Relay object's storage, so it
holds across an eviction; a new launch (another version or env) starts fresh.
Each failure logs `relay start failed: … start
attempt N, next in S s`, and the recovery logs `relay started after N failed
start attempts`.

`deploy/cloudflare/d-retired.wrangler.jsonc` is a third Worker,
`repowire-relay-d-retired`: it answers every request with `410` and a pointer
to the dashboard, and keeps nothing (observability, Logpush, tail consumers and
its workers.dev host are off). The zone route `relay.repowire.io/d/*`, more
specific than the relay's own, sends the retired `/d/{key}/...` links there,
so a URL carrying a relay key never reaches a relay Worker or its logs. Deploy
it with `wrangler deploy -c d-retired.wrangler.jsonc`; the route is applied in
clusterkit at the native relay switch.

**A restart is short.** On shutdown the relay stops taking daemons (`/health`
answers 503), fails the requests waiting on them, and closes each daemon's
tunnel with status 1012 (service restart). It then exits within about 8
seconds. A daemon that sees 1012 redials at once, then every second for 60
seconds, instead of backing off. The new relay is marked ready within seconds
of starting. The daemon log shows `relay: relay restarting, reconnecting in …`.

**Share links survive a restart.** They are stored in a `relay_shares` table, in
the file named by `REPOWIRE_RELAY_STATE_DB`, or else in the OAuth database
(`REPOWIRE_RELAY_OAUTH_DB`). With neither set, they are kept in memory and end
with the process, and the relay logs that when it starts. Each owner's
[home machine](../concepts/machines.md#home) is kept in the same place, in
a `relay_homes` table. The file is in WAL mode, so recent writes can sit in
its `-wal` file: back it up with `sqlite3 <file> ".backup <copy>"`, not by
copying the `.db` alone.

**Relay keys are recorded, by hash.** The same file holds a `relay_keys` table:
one row for each key a daemon has dialled with, or `/api/v1/register` has
issued. A row stores the key's SHA-256 hash, its tenant, a public key id, and
whether the relay issued the key (`minted`) or first met it in use (`seen`). It
never stores the key itself. Any well-formed key can dial or be registered,
so new rows are rate-limited per client (3, then one a minute) and overall (20,
then one a second). The client address comes from the same settings as OAuth
registration (`REPOWIRE_RELAY_OAUTH_PROXY_MODE`: `cloudflare-worker` on the
hosted relay, `gclb` with `REPOWIRE_RELAY_OAUTH_GCLB_FORWARDING_IP` behind
Google's load balancer). A key over the limit is recorded on
a later dial, and a key already in the table costs nothing. A dial over the
limit still connects, and a key whose row cannot be written is still accepted.

**Rotation** (`repowire advanced relay rotate-key`, `POST /api/v1/keys/rotate`)
adds a row for the successor under the old key's tenant, and sets the old key's
`expires_at` to the overlap the rotation asked for (`overlap_seconds`, at most 24 hours, and 24 hours when it names none); ending the overlap early sets `revoked_at`. The
relay loads the rows that differ from a plain key (a successor, a key with an
expiry or a revocation) when it starts, and refuses to start if it cannot read
them, so a rotated key never works again after a restart. When a key ends, the
relay closes its daemon connections and event streams with close code 4001.
A request that later carries a retired key (expired after its overlap, or
revoked) is refused with 401, as any bad key is, and is also logged:
`relay: refused a revoked key: key <key_id> of <tenant>, on "<route pattern>",
from <network>`. The network is a /24 (IPv4) or /48 (IPv6), and the route is
the pattern, never the path, which can hold a key. The key itself is never
logged. Each key is logged at most once a minute, and the next line counts the
refusals in between. Other refused keys are not logged.
A rotation spends the same new-key limit, and a relay without a state file
refuses to rotate (503).

**Paired devices** (#1143) get keys of their own, minted under the owner's
tenant (`origin = device`, with the device's name as `label`) after the owner
approves the device's claim of a one-time code (`POST /api/v1/pair`, see the
[HTTP API](../reference/http-api.md#relay-key)). A device key is a client
only: the relay refuses it for a daemon dial (`/ws/relay`), key rotation,
`revoke-previous`, pairing and listing devices (403). It has no expiry, so a
rotation of the owner's key leaves it working unless the rotation asks for
`revoke_devices`. Revoking a device sets its `revoked_at`, closes its streams
and unbinds the APNs tokens it verified (`push_bindings.key_hash`). Pairings
live in `relay_pairings`, which keeps only hashes of the code and of the
device's claim secret. A row is deleted a day after its pairing ended, when
the next code is issued. A relay without a state file refuses to pair (503).

### Tunneled frame size

The relay and the daemon each read frames of at most 16 MiB. A frame carries its body base64-encoded, so about 12 MiB of request or response body fits.
- A tunneled request larger than that gets **413** from the relay.
- A cross-machine request that large gets **413** on the sending daemon.
- A response too large becomes **502** for that request alone.

None of these reach the socket, so the tunnel stays up for every other request. A caller that goes away (a closed app request or stream) never closes the shared link either. Its frames are dropped, and a frame already on the wire is finished.

### Tunneled request deadlines

A tunneled request waits 30 seconds for the daemon by default, then gets **504**. A caller that long-polls through the relay (`POST /asks/{cid}/wait`, `POST /questions/ask-blocking`, which wait up to 50 and 55 seconds) states its own deadline in seconds with the `X-Repowire-Timeout` header. The relay caps it at 90 seconds and sends it to the daemon as `timeout_ms` in the `http_request` frame, and the daemon's relay client bounds the local request by the same value (also capped at 90), counted from when the frame arrives and ending a little before the relay's (1 second, or a tenth of a short deadline), so the daemon gives up first and nothing runs after the relay has answered 504. A request still queued for a free worker when its deadline passes is dropped unrun. A response whose body the daemon's relay client cannot read in full is never passed on as the daemon's answer: a body the deadline cuts short (an endless stream, say) gets **504**, and one whose read fails otherwise gets **502**, never the daemon's status with the part that arrived. At most half of the daemon's 16 tunnel workers may hold a deadline longer than the default at once; one more long-poll is refused at once with **429**, so long-polls cannot starve ordinary requests. The route's own cap still applies. The relay's MCP `wait` sends its wait plus 10 seconds. A relay or daemon from before this change keeps 30 seconds on its side, so both must be updated for longer polls to pass.

## Hosted relay

Enable the hosted relay with:

```bash
repowire setup --relay
```

Then use `https://repowire.io/dashboard` for remote dashboard access.

The relay landing page accepts the relay key from setup and redirects to the dashboard when the matching daemon is connected. Missing, invalid, or disconnected keys return to the landing page with an inline error.

The logged-out landing page plays a decorative dotted orb → Repowire R reveal once on arrival, then holds the mark. It does not reflect peer or connection status. Reduced-motion preferences show the static R, which also remains visible without JavaScript. The relay-key form is available throughout.

### Cloudflare-native relay: intentional differences

`relay-native/wrangler.jsonc` holds two Workers, as `deploy/cloudflare` does: a
plain `wrangler deploy` deploys the shadow (`repowire-relay-native-shadow`), and
`wrangler deploy --env production` deploys the production native relay
(`repowire-relay-native`) on its own D1 database and OAuth KV namespace, with
`OAUTH_ISSUER=https://relay.repowire.io`. Its secrets (`OAUTH_KEY`, `APNS_*`) are
set with `--env production`. It keeps no invocation logs, since some request
URLs carry a secret. Its workers.dev host stays on until the native switch's
canaries have run, then a deploy turns it off.


The hosted relay is being moved to a Cloudflare-native build (`relay-native/`), which answers as the Go relay does. Its conformance suite (`scripts/relay-conformance.py`) checks that. Where it differs on purpose, the difference is listed here. On Cloudflare every stored row is billed, and any well-formed key is an account, so the native relay bounds what one account can store:

| | Go relay | Native relay |
|---|---|---|
| Live share links per account | no limit | 100. One more is refused with `429 too many live share links (100); revoke some first`. Expired links don't count. |
| Share link lifetime (`ttl_secs`, `repowire advanced share --ttl`) | any positive number of seconds | at most 2592000 (30 days), the default. More is refused with `400 ttl_secs must be at most 2592000 (30 days)`. |
| Legacy `/d/{key}/...` links (the relay key in the URL) | tunnelled to the key's daemon | retired. `relay.repowire.io/d/*` is answered `410` by `repowire-relay-d-retired`, a Worker that keeps no logs; on any other hostname the native relay answers `404`. No current client makes these links; sign in at `/dashboard` instead. |
| `/peers/{peer}/pane` and anything under it (the pane view, removed from the daemon in #665) | the stream is still routed to the owner's cookie; the snapshot is tunnelled | refused `404` before any key is read, for every credential and any spelling the daemon would read as the same path, since daemons from before #665 still serve it |

Three tunnel details differ as well:

| | Go relay | Native relay |
|---|---|---|
| Path of a tunneled request | sent to the daemon decoded (`r.URL.Path`), so an escaped character takes effect at the daemon: `%2F` becomes a path separator, `%3F` starts a query, `%23` starts a fragment | sent as the client wrote it, escapes kept, so an escaped character stays inside its path segment |
| `X-Repowire-Timeout` | read with Go's `ParseFloat` | read the same for decimal seconds and `inf`. Other spellings may differ: native reads `0x10`, `0b1` and `0o7` as numbers and caps `1e400` at 90 seconds, where Go uses the 30-second default for all four |
| A daemon's `daemon_id` and install id | any length | at most about 16 KiB together, the limit on what a socket can keep through hibernation. A longer dial is refused with `400 daemon_id or install is too long`. |

Native's path handling is deliberate: an escaped `/`, `?` or `#` in a client's path cannot change which daemon route it reaches, or split the path into a query or a fragment.

When a relay-wide limit refuses a request (OAuth client registrations, new keys, pairing claims), native logs `limit <name>: relay-wide ceiling reached` in its Workers logs, at most once a minute per limit and isolate. The line names only the limit. Go logs nothing for this.

Remote MCP sign-in uses Cloudflare's OAuth library (`workers-oauth-provider`) instead of a port of Go's, so OAuth grants do not carry over: each remote MCP client signs in again once after the switch. Scopes (`agents:read`, `agents:write`), the 15-minute access token, the 30-day grant, a reused refresh token revoking its whole grant, Go's checks on a client registration, its protected-resource metadata and its `/oauth/revoke` (`200` whatever the token) are kept. Two details differ:

| | Go relay | Native relay |
|---|---|---|
| Consent with a key in its rotation overlap | approved, until the overlap ends | refused: `409` and the consent page with "this key was rotated; use its successor". Denying still works. A rotation often answers a leak, and the overlap exists so daemons keep connecting, not so the old key can approve apps. |
| Client registrations from one address | 5, then 1 a minute (`429`, `Retry-After: 60`) | 10, then 1 every 5 seconds (`429`, `Retry-After: 5`). Hosted connectors call out from a shared egress pool (claude.ai's documented connector ranges are shared by every customer), so one address can carry many users. The relay-wide limit (20, then 5 a second) is the same on both. |

Frames to the daemon are the same bytes from either relay: keys sorted at every level, as Go writes its maps, and the 16 MiB frame limit counted in UTF-8 bytes. A test pins this against a golden captured from the Go relay (`relay-native/test/fixtures/frames.golden.json`).

**Request logs on Cloudflare.** Both Cloudflare relays, the container relay
(`deploy/cloudflare`) and the native relay, write one JSON line per request in
the same shape (`relay-native/src/reqlog.ts`): `message: "request"`, the
route's `class` and `route` template (such as `/s/:share_id/ask`), `method`,
`status`, `outcome` (`ok`, or `exception` for a 500 the Worker threw),
`duration_ms`, the deploy's `version`, and a dial's `daemon_id`. A raw path or
query never appears, since some carry a relay key or a share id; a path
tunnelled to a daemon is `/:tunneled`. Production keeps no invocation logs,
so these lines are the per-request record.

Workers Logs attaches the request's URL to every console event, whatever the
line says, so a request whose URL holds a capability (a share link `/s/{id}`
or `/api/v1/share/{id}`, a legacy `/d/{key}/` path, or `?api_key=`) gets no
line at all, and the Workers write nothing else to the console while handling
one. The container relay's Worker hands its Relay object the route's template
as the URL, and the real path and query in an internal header that the object
restores only for the relay itself, so the object's own lines (a drain, a
start, a hold) never carry one either; a request reaching the object without
that header is refused with a 500. A failure while serving a capability URL is
answered with a 500 rather than thrown, so the platform writes no exception
event holding the URL. Request headers are not attached to
those events today; the leak drill checks that on every run.

## Self-hosted relay

Self-hosting runs the same relay server under your own deployment and points the daemon at your relay URL.

**Upgrade the relay before its daemons.** From v0.23.6 the daemon sends its
relay key in an `Authorization: Bearer` header on the WebSocket dial, and no
longer in the `api_key` query parameter. A relay older than v0.23.6 reads only
the query, so it refuses a newer daemon with 401. The daemon then reports
`relay refused the key (401)` with an upgrade hint, and does not retry with the
key in the URL. A v0.23.6 relay accepts both forms. It logs
`daemon "<id>" sent its relay key in the URL; upgrade it` once for each daemon
still sending the query form. A later release will stop accepting the query
form. Any proxy in front of the relay must pass `Authorization` on the upgrade
request.

## Diagnosing a disconnected relay

If the dashboard login bounces back to the landing page with `no_daemon`, or peers do not appear in the remote dashboard, the daemon's relay client is not connected — the relay has no daemon to bind the session to. Check live relay state on the local daemon:

```bash
curl -s http://127.0.0.1:8377/health | jq .relay
```

The `relay` block reports the real connection, not just the config flag:

- `status: connected` — the relay client holds a live WebSocket.
- `status: connecting` — the reconnect loop is running but not yet connected.
- `status: down` — relay is enabled but not connected; `last_error`/`last_error_at` carry the cause. Hitting `/health` also lazily relaunches the loop if it had stopped.
- `status: disabled` — relay is not enabled in config.

A `last_error` of `machine_id_taken` means another machine is connected to the relay under this machine's name (two machines with one hostname): give one of them another name with [`daemon.machine_name`](../reference/configuration.md#daemonmachine_name) and restart its daemon.

`relay_mode` remains the config intent (`relay.enabled`); `relay.status` is the truth. The relay client pings the relay every 20 seconds and reconnects when a ping goes unanswered, so a half-open connection is detected rather than silently wedging. Two links are checked sooner, with a 5-second wait for the pong: a new link gets its first ping 3 seconds after it connects, so a link that never worked (the first one to a relay mid-rollout) is replaced in seconds. And after the host sleeps (seen as the wall clock running ahead of the monotonic clock), the link is pinged within 2 seconds of waking, so a link that died in sleep is replaced in seconds, not the 40 it took before; the log records `relay: the host slept; checking the link now`. A frame being written counts as progress. A large tunneled response on a slow uplink can take longer than one ping, and the ping waits behind it. So the client sends no ping while a frame is being written, or while the bytes written so far could still be leaving the socket buffer at 64 KiB/s. At most 8 MiB is counted as still waiting after a write returns, so this lasts about 2 minutes at most. A ping holds the writer, so no frame can get in front of it. A frame still being written after 30 seconds plus its size at 64 KiB/s closes the link, as does an unanswered ping once nothing is draining. A request or stream that ends, such as the app closing a live view, never closes the shared link. Its remaining frames are dropped, and a frame already on the wire is finished. A failed dial is retried after 1 second, doubling to 30 seconds. While the relay answers with a 5xx (its load balancer is up and the relay is coming back, as after a deploy or a rescheduled pod), the wait stops at 10 seconds, so the daemon is back within about 10 seconds of the relay. The daemon log records each reconnect's cause (`relay: ping timeout` or `relay: a N-byte frame has been writing for …`), and any frame write that took 5 seconds or more.

## Push notifications

The relay sends APNs pushes for the [iOS app](../use/features/ios-app.md), which is the `ios` surface of the [human inbox](../concepts/human-inbox.md). The daemon decides what reaches the human and owns the device tokens (`/push/devices`, stored in its SQLite state); each push frame it sends over the relay WebSocket names its target tokens. The relay only holds the APNs key, and answers each frame with APNs' outcome, which the inbox records as the push's receipt.

Configure the relay with all four variables, or none to leave push off:

| Variable | Value |
| --- | --- |
| `REPOWIRE_RELAY_APNS_TEAM_ID` | Apple developer team id |
| `REPOWIRE_RELAY_APNS_KEY_ID` | Key id of the `.p8` APNs auth key |
| `REPOWIRE_RELAY_APNS_KEY_PATH` | Path to the `.p8` file |
| `REPOWIRE_RELAY_APNS_TOPIC` | The app's bundle id (`io.repowire.app`) |
| `REPOWIRE_RELAY_APNS_BINDINGS_DB` | Optional. SQLite path for device-token bindings, so they survive a relay restart. Without it they are kept in memory. |

The relay sends a push only to device tokens bound to the pushing daemon's relay key. A token binds once the device proves it holds the token; knowing a token is not enough, because Apple treats tokens as identifiers, not secrets. The binding works like this:

1. The app registers its token with `POST /push/devices` through the tunnel.
2. Once the daemon accepts the registration, the relay sends that token a background push (no alert or sound) carrying a random nonce. Only the device that holds the token receives it.
3. The app echoes the nonce to `POST /push/devices/verify {token, nonce}`. The relay answers this route itself; it is not tunneled.
4. The token binds to the registering user only if the nonce matches within 10 minutes and the echo arrives under the same relay key. Each nonce works once.

Another tenant who registers your token triggers a challenge on your phone that they cannot read, so they cannot take the binding. Each key has its own challenge per token, so their registrations cannot replace yours and block your phone from verifying. One key may have at most 20 open challenges. A verified registration under a different key does move the token, since only the phone's holder can complete one. A tunneled `DELETE /push/devices/{token}` unbinds the token for its owner. Challenges count toward the push rate limit.

A token not bound to the pushing daemon's key is skipped and reported back as unbound. The daemon keeps it, and the app re-registers and re-verifies on its next launch. One key holds at most 20 bindings, and the oldest is dropped first.

Each push names an environment per device (`sandbox` for development builds, `production` otherwise). The relay checks a rate limit of 30 pushes per minute per relay key as each frame arrives, and sends from a bounded queue (4 workers, 16 queued per daemon connection). It refuses at once anything over either limit, and sends to at most 10 devices per push. Tokens APNs rejects as unregistered or invalid are reported back to the daemon, which deletes them. Failures are recorded on the message's trace as `surface_failed` with `surface: ios`.

## Related

- [Relay access](../use/features/relay-access.md)
- [Auth and security](security.md)

## Remote MCP and OAuth

See [Relay MCP](../reference/relay-mcp.md) for the OAuth connection flow, remote tools, token refresh and revocation, and portable/Claude plugin installation. The remote surface is a scoped companion to the local daemon MCP tools.

OAuth-enabled relay deployments use one replica and a retained RWO volume. The
Recreate rollout briefly disconnects clients while the relay pod restarts; durable
grants survive, and daemons reconnect through their existing relay transport.

The hosted deploy workflow selects `oauth.proxyMode=gclb` and reads the gateway's
forwarding IP into `oauth.gclbForwardingIP`. Registration limits verify the GFE
socket source and Google's appended `X-Forwarded-For` suffix. Cloudflare's visitor
header is trusted only when the load balancer's recorded source is Cloudflare;
direct-origin requests are limited by the IP Google recorded instead. No
Cloudflare-only firewall or Cloud Armor policy is required for this selection.

The chart defaults to `direct` for self-hosters. Startup logs state the configured
mode. After rollout, verify registration budgets through Cloudflare and directly
through the gateway; the pod-level header path has not been measured on the live
service yet. Adding a sidecar or changing the gateway type requires revisiting
this trust chain. Health checks, local daemon endpoints, and established MCP
connections do not pass through the registration limiter. See the
[relay MCP reference](../reference/relay-mcp.md) for header fallbacks and CIDR
maintenance.
