# Relay deploys: fewer and shorter outages

Status: accepted, revision 2 (reviewed as sound by a Codex design review).

## Problem

Every relay deploy is a full outage for the phone app, the dashboard and every
daemon's tunnel. On 2026-11-30 the relay deployed 10 times, and each deploy
dropped the tunnel:
- the daemon log shows `EOF`;
- then several `503` on redial;
- then reconnected 10 to 18 seconds later.

For example, the deploy at 10:11:10Z gave EOF at 10:15:25 and the daemon was
connected again at 10:15:43. The drops at 03:57, 04:35, 04:58, 07:19, 07:36,
07:46, 08:03, 08:45, 08:59 and 10:15 each follow a deploy by about 4 minutes.
Prass: "the chat sync feels off and the relay keeps disconnecting".

Every deploy also silently revokes every share link. They live only in the relay
process's memory (`relayserver/tokens.go`).

## Causes

1. **Deploys are frequent.** `relay.yml` deploys on any push to `main` that
   touches the relay image's inputs, including daemon-only and dashboard-only
   changes.
2. **The old pod goes before the new one is ready.** The chart uses `Recreate`
   and enforces one replica, because MCP OAuth state is one SQLite file on a
   ReadWriteOnce volume. The relay is down from the old pod's exit until the new
   pod is scheduled and started, is ready, is attached to its network endpoint
   group, and passes the Google load balancer's health check (every 15 seconds).
   Each of those steps takes time of its own; the health check is only one.
3. **Daemons are not told.** On SIGTERM the relay runs `http.Server.Shutdown`,
   which leaves hijacked WebSockets alone. Each daemon sees a bare EOF, then
   backs off 1, 2, 4 and 8 seconds.

## Design

Two pull requests, each useful alone. After both, the outage is measured; no
latency is promised in advance.

### PR A: deploy less, lose nothing

**1. Deploy on purpose.** `relay.yml` deploys:
- **on a push to `main`**, only for what changes the hosted relay's behaviour or
  its runtime security at once: `daemon-go/relayserver/**`, `daemon-go/main.go`,
  `daemon-go/go.mod`, `daemon-go/go.sum`, `Dockerfile`, `.dockerignore`,
  `charts/repowire-relay/**` and the workflow itself;
- **on a release tag (`v*`)**;
- **on `workflow_dispatch`**, run deliberately by the relay owner or the
  orchestrator;
- **daily at 04:00 UTC (`schedule`)**, only if the image inputs changed since the
  deployed commit. The deployed image tag is that commit's sha. The job diffs
  `daemon-go/**`, `web/**`, `Dockerfile`, `.dockerignore` and the chart against
  `main`, and deploys only when the diff is non-empty and CI on `main` is green.

Everything else that is in the image waits for one of those deploys:
- `web/**`, the hosted dashboard (amended 2026-12-02: a push now deploys it, see
  below);
- `daemon-go/cli/**`, which does contain the relay's entrypoint (`runRelay`) and
  argument parsing;
- `config/**` and the daemon-side packages.

That is a policy choice, not a claim that they are irrelevant. A change that
needs the relay sooner gets a manual dispatch.

**Every deploy, of any kind, is one candidate commit, run one at a time:**
- It pins one candidate sha at the start. The full CI run on `main` must have
  succeeded for exactly that sha (the deploy waits for it), and that is the sha
  it builds and deploys.
- All deploys share one `concurrency` group, without cancel-in-progress, so a
  push, the schedule, a tag and a manual dispatch never overlap.
- Before building, it reads the live deployment's image tag (the concurrency
  group keeps it current until `helm upgrade`). It
  deploys only if the candidate is a descendant of that commit
  (`git merge-base --is-ancestor live candidate`). A queued older run therefore
  cannot roll back a newer deploy.
- A candidate that is already live ends the run successfully without
  deploying. A deploy is an outage, so re-deploying the same code needs the
  explicit `force` input on a manual dispatch.
- A live tag that is missing, malformed or not in history fails the run loudly;
  it is never treated as "deploy anyway".

**2. Build every image on pull requests, without deploying.** A separate,
unprivileged workflow builds the relay image for any pull request that touches
its inputs (`daemon-go/**`, `web/**`, `Dockerfile`, `.dockerignore`). It holds no
cloud credentials and never pushes or deploys. Breakage shows up before merge.

**3. Share links survive restarts.** Shares move to a `relay_shares` SQLite
table, read and written directly with no cache to diverge.

- **Where:** in the database at `REPOWIRE_RELAY_OAUTH_DB` when the relay has one,
  as the hosted relay does, but in its own table, so shares that never expire do
  not inherit OAuth's expiry rules. A new `REPOWIRE_RELAY_STATE_DB` may name a
  database for a relay without OAuth. With neither, shares stay in memory as
  today, and the relay logs that at start.
- **Durability:**
  - creating or revoking a share commits before the call succeeds;
  - a database error fails the call, so a revoked link never comes back;
  - lookup and listing both drop expired shares;
  - the identity, the peer (name and `peer_id`) and the permissions are stored
    as given.
- **Startup:** an unreadable share table fails the relay's start, rather than
  starting with no shares.
- **Rollout:** links created before this deploy are lost once. They exist only
  in the old process.

### PR B: shorter deploys

**4. Shutdown drains, then hands daemons off.** On SIGTERM, within a total
budget of 8 seconds, well under the pod's 30-second grace:
1. **Drain, atomically:**
   - set `draining`;
   - `/health` answers 503, so the pod is no longer ready;
   - new daemon WebSocket upgrades are refused with 503.

   `draining` is set under the same lock that registers a daemon connection, so
   no upgrade can register after the drain begins. Nothing new attaches to the
   old pod.
2. **Fail work in flight promptly:**
   - pending tunneled requests and streams get their error now, through the
     existing failure and unregister paths;
   - cross-machine work waits on its target the same way, so it fails on the
     same path;
   - no new work is given to a draining connection.

   Nothing cancels a write already on the wire, a daemon socket's request
   context or the base context, all of which must still be live for step 3.
3. **Close every daemon socket with status `1012`** (service restart),
   concurrently. A close waits for a frame already being written to finish, then
   sends 1012 and waits for the reply. Only after its close is a connection
   retired, which fails writes still waiting for it. Retiring first would cancel
   the write on the wire, and the WebSocket library answers that by closing the
   socket hard: a busy daemon would see EOF. Each wait is capped at 5 seconds by
   the library, and the drain as a whole by 5 seconds. A per-socket cap below
   that is not possible: the library cannot cut short a close it has begun. No
   network call runs under the server's lock.
4. **Only then is the base context cancelled**, followed by
   `http.Server.Shutdown` with the remaining budget, so long-lived event
   streams end rather than hold it open. The order matters:
   - each daemon socket's handler reads under its request context, and closes
     the socket hard when that context ends;
   - so cancelling before step 3 would turn the intended 1012 into a bare EOF.

**5. Daemons reconnect quickly, within bounds.** When a daemon's tunnel ends
with `1012`, it opens a restart window of 60 seconds, measured on a monotonic
clock from that close. Neither a reconnect nor a further 1012 resets the
window, since a redial may still reach the draining pod; a 1012 after the window
has ended opens a new one.

Inside the window:
- the first redial is immediate, after only up to 250 ms of jitter;
- every dial failure retries after 1 second plus up to 250 ms of jitter;
- this covers any failure: 503, 502, EOF, refused, timeout.

After the window, the usual doubling backoff resumes. The 1012 close status is
classified deliberately, not lost in error wrapping.

This is a reconnect policy, not a handoff: there is no new pod to hand to until
the rollout makes one. It only helps daemons running the new build; older ones
keep their backoff until they are switched.

**6. Admit the new pod sooner.**
- The `HealthCheckPolicy` interval goes from 15 seconds to 5.
- The readiness probe starts after 1 second and runs every 2 seconds, instead
  of 5 and 10.

These shorten some of the steps, not the scheduling, volume attach or
endpoint-group attach.

There is no preStop sleep. With `Recreate` it would only lengthen the outage.

## What a restart still loses

This is transport, not identity.
- **Lost:**
  - tunneled HTTP and MCP requests in flight;
  - event streams;
  - queued and active cross-machine work, and its pending replies;
  - the in-memory OAuth registration rate counters.
- **Kept:** API keys (derived from the key itself), OAuth grants, tokens, codes,
  replay protection and the sealing key, which are already persisted. After
  PR A, shares are kept too.

**A lost request has an unknown outcome.** A tunneled request whose answer is
lost may already have run (an ask, a spawn, a POST). Nothing replays it
automatically. The caller gets an error and checks the state, as for any
dropped connection.

## Measuring

After each PR, one deliberate deploy with these watched:
- pod deletion, new pod start and readiness (`kubectl get events`);
- endpoint-group attach and load-balancer health;
- the daemon log, from `connection lost` to `connected`;
- the first successful phone request through the relay.

The measured outage is reported. It replaces any estimate.

## Not now: true zero-downtime

Running old and new pods side by side needs:

1. **State any pod can use.** The chart deliberately keeps one owner of the
   OAuth and share SQLite file. ReadWriteOnce limits the volume to one node, not
   one pod, but SQLite across pods is not something to rely on. The state would
   move to a shared store, or behind a single-owner state service.
2. **Routing to the right pod.** A daemon's tunnel lives in one pod's memory. A
   phone request reaching another pod finds "no daemon connected". Marking the
   old pod unready and sending `1012` is still lossy, because endpoint removal
   propagates asynchronously. Real zero-downtime needs ownership of each tunnel
   and forwarding between pods.

Serving the dashboard separately from the relay would let dashboard changes
deploy without touching the tunnels; that is an optional later step. None of
this is justified while deploys are rare and short.

## Tests

- **PR A:**
  - **Workflow:**
    - a daemon-only merge does not deploy;
    - a `relayserver/**`, `main.go`, `go.mod` or (amended 2026-12-02) `web/**`
      merge does;
    - the daily run deploys only on a diff;
    - a candidate that is already live is a no-op unless forced, and a stale
      one is refused;
    - the pull-request build has no credentials and no push.
  - **Shares:**
    - create, restart (same database) and open;
    - revoke, restart and confirm it stays revoked;
    - expiry on lookup and on listing;
    - shares that never expire;
    - identity, peer and permissions preserved;
    - a failed database write fails the create and the revoke;
    - an unreadable table fails start;
    - with no database, shares stay in memory, with a log line.
- **PR B:**
  - **Drain:**
    - after SIGTERM `/health` is 503 and a new upgrade is refused;
    - a concurrent upgrade during the drain does not slip in;
    - pending work fails promptly;
    - a peer that never answers the close does not exceed the budget.
  - **Reconnect:** after a 1012 the first redial is immediate. The client then
    retries at about 1 second through mixed dial failures inside the window, does
    not reset the window on a short-lived reconnect, and backs off after it.
  - **Order:** cancelling cross-machine work leaves the daemon socket open
    until its 1012.

## Amendment, 2026-12-02: the hosted dashboard deploys on push

`web/**` now deploys the relay on a push to `main`. The hosted dashboard people
sign in to is the relay's (`repowire.io/dashboard` hands off to it), and the
daily schedule proved unreliable as its only path: GitHub ran the 2026-12-01
run at 22:11 UTC and skipped 2026-12-02, so #751 sat undeployed while
`web.yml` (which deploys the landing site, not this dashboard) reported
success. A web merge now costs one short restart (above). The schedule stays as
a backstop for the other image inputs.

## Amendment, 2026-12-02 (#768): the hosted dashboard is served apart from the relay

The relay's route sends `/dashboard` and `/_next` on `relay.repowire.io` to the landing site's nginx (`repowire-web`), which already holds the same static export. Its `relay.repowire.io` server block serves `/dashboard`, a static page, to any browser holding the sign-in cookie and sends one without it to sign in; nginx never reads or forwards the key. The relay checks the cookie on every API call the page makes; as it opens, the page asks the relay `GET /auth/check` (204 or 401) itself and sends a refused browser back to sign in. (Until the PQC audit fix, nginx asked the relay `GET /auth/check` first, which forwarded the raw key over in-cluster HTTP.) Everything else on that host stays on the relay. Step two removes the web build from the relay image and `web/**` from `relay.yml`, so a web merge redeploys only `repowire-web` and never restarts the relay. No new pod, Service or load-balancer backend: `repowire-web` is already a backend of the gateway.

Step two (done): the relay image no longer builds or carries the web export, `relay.yml` no longer deploys on `web/**`, and the route also sends the dashboard's `/brand` images and `/favicon.ico` to `repowire-web`. The relay's own `/dashboard` handler remains for a locally built relay with `web/out` beside it.
