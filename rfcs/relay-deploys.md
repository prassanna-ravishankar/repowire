# Relay deploys without outages

Status: draft for review.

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
That is the image build, then the rollout. Prass: "the chat sync feels off and
the relay keeps disconnecting".

Every deploy also silently revokes every share link. They live only in the
relay process's memory (`relayserver/tokens.go`, `tokenStore.shares`).

## Causes

1. **Deploys are frequent.** `relay.yml` deploys on any push to `main` that
   touches `daemon-go/cli/**`, `daemon-go/relay/**`, `daemon-go/config/**`,
   `web/**`, `go.mod` and more. Most of these are daemon-only or dashboard-only
   changes.
2. **The old pod goes before the new one is ready.** The chart uses
   `strategy: Recreate`, because MCP OAuth state is one SQLite file on a
   ReadWriteOnce volume and the chart refuses more than one replica. The relay
   is down from the old pod's exit until the new pod passes the Google load
   balancer's health check. That check runs every 15 seconds
   (`HealthCheckPolicy`), which is where the 503s come from.
3. **Daemons are not told.** On SIGTERM the relay runs `http.Server.Shutdown`,
   which does not close hijacked WebSocket connections. Each daemon sees a bare
   EOF when the process exits, then backs off 1, 2, 4 and 8 seconds through the
   503s.

## Design

The aim is a deploy that is rare and short, not a new architecture. True
zero-downtime is in "Not now" below, with what it would take.

### 1. Deploy the relay on purpose, not on every merge

`relay.yml` changes:

- **When it deploys:**
  - on `workflow_dispatch`, run deliberately (`gh workflow run relay.yml`) by
    the relay owner or the orchestrator, batching whatever has merged;
  - on release tags (`v*`), so a release brings the relay to the same code;
  - on a push to `main` only for changes that need the hosted relay at once:
    `daemon-go/relayserver/**`, `charts/repowire-relay/**`, `Dockerfile`,
    `.github/workflows/relay.yml`.
- **Batched instead of deployed on merge:**
  - `web/**`, because the relay serves the dashboard, and a dashboard change
    can wait for the next deliberate deploy;
  - `daemon-go/cli/**`, `relay/**` (the daemon's own relay client) and
    `config/**`, because none of them change what the hosted relay does.

  They are compiled into the image, but not used by `repowire relay start`.
- **Pull requests:** the image still builds on every pull request that touches
  those paths, so breakage shows up before merge.

**The hosted dashboard is still refreshed.** `web/**` and the other batched
paths ship in the relay image, so they need a refresh path, or the dashboard at
relay.repowire.io goes stale.

A **daily scheduled run** (`schedule`, 04:00 UTC) handles it:
- It reads the commit the live relay runs (the deployed image tag, which is the
  commit sha).
- It compares that commit with `main` over everything the image is built from:
  `daemon-go/**`, `web/**`, `Dockerfile` and the chart.
- It deploys only when that diff is non-empty and CI on `main` is green.
- A day with no image change deploys nothing.

Release tags deploy too. So a merged dashboard change is live within a day at
most, in one batched deploy rather than one per merge, or sooner on a manual
dispatch.

### 2. Make a deploy short

**The relay hands daemons off on shutdown.** On SIGTERM, before the HTTP
shutdown, the relay closes every daemon socket with status `1012` (service
restart), and closes event streams. A daemon that sees `1012`:
- redials at once, with no backoff;
- retries every second while the relay answers 503, instead of doubling up to
  30 seconds. The cap is lifted after 60 seconds, so a real outage still backs
  off.

Phone and dashboard requests in flight get an error, not a hang.

**The new pod is admitted fast.**

| Setting | Now | Proposed |
|---|---|---|
| `HealthCheckPolicy.checkIntervalSec` | 15 | 5 |
| readiness probe | `initialDelaySeconds` 5, `periodSeconds` 10 | 1 and 2 (the relay serves `/health` within a second of starting) |

The outage becomes the process restart plus at most one health-check interval:
about 5 to 8 seconds, instead of 10 to 18.

**Share links survive deploys.** Shares move from memory into the OAuth SQLite
database that is already on the persistent volume: a `shares` table, written
when a share is created or revoked, read on start. Expired rows are dropped
when listed, as today. This fixes the silent revocation on every deploy.

## Not now: true zero-downtime

Running old and new pods side by side (rolling update, `maxSurge` 1,
`maxUnavailable` 0) needs two things the relay does not have:

1. **State any pod can use.** OAuth grants and shares are one SQLite file on a
   single-owner volume, and a second pod cannot mount it. They would move to a
   shared store (Cloud SQL, Firestore), or to a small single-owner state
   service that the relay pods call.
2. **Routing to the right pod.** A daemon's tunnel lives in one pod's memory. A
   phone request that reaches the other pod finds "no daemon connected". The
   old pod would drain by marking itself unready, then sending `1012`, so
   daemons move to the new pod. Requests in that gap still fail, so the cleaner
   answer is cross-pod forwarding.

With deploys rare and about 5 to 8 seconds long, this cost is not justified
now. It is the path if the relay ever needs more than one replica for load.

## Tests

- **Relay:**
  - on shutdown it closes daemon sockets with 1012 before `Shutdown`;
  - a daemon client seeing 1012 redials within a second;
  - redials stay at 1 second while answered 503, then back off after the cap.
- **Shares:**
  - a share created before a restart of the relay process (same DB) is still
    valid after it, and a revoked one is not;
  - an expired one is dropped.
- **Workflow:**
  - a dashboard-only or daemon-only merge does not deploy;
  - `workflow_dispatch` and a `v*` tag do;
  - a `relayserver/**` merge does.
- **Live:**
  - after the change, one deliberate deploy with the daemon log watched;
  - expect `relay: connection lost … 1012` and a reconnect within about 8
    seconds;
  - a share link still opens after the deploy.
