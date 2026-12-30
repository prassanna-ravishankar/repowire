# Self-hosting the Cloudflare-native relay

The relay in `relay-native/` is the one behind `relay.repowire.io`: a Cloudflare Worker with Durable Objects, D1 and KV. This page deploys it to your own Cloudflare account with `wrangler`.

!!! warning "Unsupported"
    The self-hosted relay is the Go relay, `repowire advanced relay start`, which runs as one process on a machine of yours (see [Self-hosted relay](relay.md#self-hosted-relay)). Running the Cloudflare-native relay in your own account is possible but unsupported: there is no compatibility promise across releases, and no help with your account, limits or billing.

The examples use `relay.example.com` as the relay's hostname and `my-relay` as the name of the Worker and the database. Replace both with your own.

## What it runs on

`relay-native/wrangler.jsonc` declares everything the relay uses. You create the D1 database and the KV namespace once; a deploy creates the rest.

| Resource | Binding | What it holds |
|---|---|---|
| Worker | | The relay: the tunnel, the HTTP API, `/mcp`, and the dashboard. |
| Static assets | `ASSETS` | The dashboard, built from `web/` into `web/out`. |
| Durable Object `Tenant` | `TENANT` | One object per account: its connected daemons, home machine and in-flight requests. |
| Durable Object `Limiter` | `LIMITER` | Abuse limits: one object per client network, one per relay-wide limit, and one per account that issues pairing codes. |
| Durable Object `Bell` | `BELL` | Wakes a pairing's waiting requests, one object per pairing. |
| Durable Object `Managed` | `MANAGED` | The hosted relay's Managed machine. Off, and unused, unless `MANAGED_ENABLED` is set. |
| D1 database | `RELAY_DB` | Relay key hashes, pairings, share links, push bindings, and OAuth revocations. Its tables are the files in `relay-native/migrations/`. |
| KV namespace | `OAUTH_KV` | Remote MCP sign-in: registered apps, grants and tokens (Cloudflare's `workers-oauth-provider`). |
| Version metadata | `CF_VERSION_METADATA` | The deploy's version id, reported by `/health` and in the request logs. |

The Durable Object classes use SQLite storage, the kind the Workers Free plan supports. The free plan has [daily limits](https://developers.cloudflare.com/durable-objects/platform/pricing/) on requests and on rows read and written.

## What you need

- A Cloudflare account.
- Node.js 22.19 or later, and npm.
- A clone of the repository at the release tag your daemons run (`git checkout v0.X.Y`).

## Deploy

The config has two targets. A plain `wrangler` command uses the top level of `wrangler.jsonc`, which is the one to edit. `--env production` is the hosted relay's own Worker, database and namespace: do not use it. Because that environment exists, wrangler warns that no target environment was specified; the top level is the intended one here.

1. Build the dashboard, which the Worker serves as static assets:

    ```bash
    cd web && npm ci && npm run build && cd ..
    ```

2. Install the Worker's dependencies and sign in to Cloudflare. The remaining steps run from `relay-native/`:

    ```bash
    cd relay-native
    npm ci
    npx wrangler login
    ```

3. Create the database and the KV namespace. If wrangler offers to add them to your configuration, decline, since both bindings are already there:

    ```bash
    npx wrangler d1 create my-relay
    npx wrangler kv namespace create my-relay-oauth
    ```

4. Edit the top level of `wrangler.jsonc`:

    - Set `name` to `my-relay`.
    - In `d1_databases[0]`, set `database_name` to `my-relay` and `database_id` to the id the first command printed.
    - In `kv_namespaces[0]`, set `id` to the id the second command printed.
    - Add the relay's public origin (see [Settings](#settings)), and a route if you serve it on your own domain:

        ```jsonc
        "vars": { "OAUTH_ISSUER": "https://relay.example.com" },
        "routes": [{ "pattern": "relay.example.com", "custom_domain": true }],
        ```

    - Turn off invocation logs, which record request URLs, by replacing the existing `observability` line. Some URLs carry a secret, such as a share link's id. The relay writes its own [request log](relay.md#cloudflare-native-relay-intentional-differences) without them:

        ```jsonc
        "observability": { "enabled": true, "logs": { "enabled": true, "invocation_logs": false } },
        ```

    Without a route, the relay answers at `https://my-relay.<your-subdomain>.workers.dev`; use that origin as `OAUTH_ISSUER`.

5. Create the tables:

    ```bash
    npx wrangler d1 migrations apply RELAY_DB --remote
    ```

6. Deploy, then set the secret that remote MCP sign-in needs:

    ```bash
    npx wrangler deploy
    openssl rand -hex 32 | npx wrangler secret put OAUTH_KEY
    ```

    The deploy first runs wrangler's `build.command`, which builds the modules the Worker loads on demand and stamps the commit. Later deploys keep the secret.

7. Check it:

    ```bash
    curl https://relay.example.com/health
    ```

    It answers `{"status": "ok", "commit": "<full sha>", "version": "<deploy version id>"}`. `"dirty": true` is expected, since your `wrangler.jsonc` differs from the commit.

## Settings

The relay reads these from the Worker's environment. Set vars under the top-level `vars` in `wrangler.jsonc` and deploy. Set secrets with `npx wrangler secret put NAME`.

| Name | Kind | Meaning |
|---|---|---|
| `OAUTH_ISSUER` | var | The relay's public origin, `https://relay.example.com`, with no trailing slash. Remote MCP clients sign in against it, and `/mcp` and the consent form refuse a browser request from any other origin with `403`. Unset, remote MCP is off: its OAuth endpoints answer `404`. It matches the Go relay's `REPOWIRE_RELAY_OAUTH_ISSUER`. |
| `OAUTH_KEY` | secret | Signs the consent page's pending request and keys the ids OAuth grants are filed under. Without it, the consent page answers `503`. |
| `APNS_KEY` | secret | Push notifications: the `.p8` key from Apple, as PEM or as its base64 body on one line. |
| `APNS_TEAM_ID`, `APNS_KEY_ID`, `APNS_TOPIC` | var | Push notifications: the Apple team, the key's id, and the app's bundle id. |
| `RELAY_HOLD` | var | `"1"` holds the relay while you copy data in or out. See [Holding the relay](#holding-the-relay). |
| `OPENAI_APPS_CHALLENGE` | var | Only for registering your relay as an OpenAI app: the domain verification token, served at `/.well-known/openai-apps-challenge`. Unset, that path answers `404`. |

Leave these unset:

- `MCP_TEST_AUTH` is for development and CI. Set to `"1"` with any `OAUTH_ISSUER` that is not an `http` loopback origin, it makes `/mcp` refuse every request with `500`.
- `APNS_ENDPOINT` is for a local test stub.
- `MANAGED_*` and `GITHUB_CLIENT_*` configure the hosted relay's Managed machine. With `MANAGED_ENABLED` unset it is off, and the `managed_*` tables stay empty.

**Push** is off unless all four `APNS_*` values are set. If only some are set, push is refused with `push is misconfigured on this relay`, naming the four it needs. An APNs key only signs pushes for apps in its own Apple team, so a self-hosted relay cannot push to the published Repowire iOS app. Leave push off unless you build the app under your own team.

**Changing `OAUTH_KEY`** ends every OAuth grant: the relay refuses a token filed under another key, so every remote MCP client signs in again. Run the `secret put` command from step 6 again to change it.

### Holding the relay

With `RELAY_HOLD` set to `"1"` and deployed:

- Every HTTP request and daemon dial, `/health` included, gets `503` with `Retry-After: 30`. No route runs.
- A daemon that was already connected is not dropped by the deploy itself. The next frame any of an account's daemons sends closes all of that account's daemon sockets with status 1012, and the frame is not answered. The daemons then redial into the `503` until the hold lifts.
- The relay writes nothing to D1, KV or its Durable Objects' storage. Scheduled cleanup is skipped and runs after the hold.

A Durable Object that is busy when you deploy can keep running the previous version, without the hold, for up to five minutes (wrangler's default). Wait that long before you copy data out. `wrangler` commands on the database are not affected by the hold.

To lift it, remove `RELAY_HOLD` and deploy again.

## Point the daemons at it

On each machine, set the relay URL in `~/.repowire/config.yaml`:

```yaml
relay:
  enabled: true
  url: wss://relay.example.com
```

If `relay.api_key` is not set yet, `repowire setup --relay` generates one. Then restart the daemon:

```bash
repowire daemon restart
```

A key used with another relay works on yours as is: there is nothing to register first. `curl -s http://127.0.0.1:8377/health | jq .relay` shows `status: connected` once the tunnel is up. Then sign in to `https://relay.example.com/` with the key from `relay.api_key`.

For remote MCP, use `https://relay.example.com/mcp` in place of the hosted URL; see [Relay MCP](../reference/relay-mcp.md).

## Who can use it

A self-hosted relay accepts any well-formed relay key, as the hosted one does. Each key is its own account, isolated from the others, so nobody can see your machines without your key, or a share link, paired device or app you approved. But anyone who finds the URL can connect daemons of their own, and their traffic counts against your Cloudflare account's limits and bill. The relay bounds what one account can store (see [Differences from the Go relay](#differences-from-the-go-relay)), not how many accounts there are.

The relay has no allowlist of keys. To restrict who reaches it, do it in Cloudflare:

- Serve the relay on a custom domain in your own zone, and set `"workers_dev": false` and `"preview_urls": false` in `wrangler.jsonc` so it has no other hostname.
- Add a WAF custom rule on that hostname, for example one that blocks every source address outside your own networks. A phone on mobile data changes address, so an address rule also locks out the iOS app and the dashboard away from home.

Cloudflare Access does not fit in front of the whole relay: it admits a signed-in browser or a request carrying a service token, and daemons send neither.

## Moving from the Go relay

`relay-native/migrate/migrate.py` copies a Go relay's state into the native relay's D1 database, and back. Keys, rotations, home machines, pairings, paired devices, share links and push bindings carry over, so daemons, signed-in browsers and paired phones keep working with the keys they hold.

OAuth grants and tokens do not carry over, so each remote MCP client signs in again once. Client registrations do: those that have been used and have not expired are written to a separate file for KV, so a client keeps its `client_id` and does not have to be removed and added again.

The tool needs Python 3.12 or later and runs `wrangler` from `relay-native/`, so install its dependencies first. Every file it writes is readable only by you: they hold key hashes, pairing hashes and push tokens. Do not commit them, and delete them when you are done. Keep `snapshot.db`, privately, for as long as you may want to go back. Run the commands below from the repository root.

1. **Deploy the native relay held.** Follow [Deploy](#deploy) with `"RELAY_HOLD": "1"` in `vars` and without the route, so your hostname stays on the Go relay. Its `/health` answers `503`. The hold keeps the database empty, which the import requires, and keeps daemons from connecting before their home machines are in.
2. **Stop the Go relay.** From here nothing writes its database. Daemons are disconnected until step 7.
3. **Take a consistent copy** of its state database: the file named by `REPOWIRE_RELAY_STATE_DB`, or else by `REPOWIRE_RELAY_OAUTH_DB`. Copy its push bindings database (`REPOWIRE_RELAY_APNS_BINDINGS_DB`) too if push was on, and its OAuth database if that is a file of its own. With the relay stopped, `sqlite3 state.db ".backup snapshot.db"` makes one. Do not copy the file itself: `migrate.py` ignores any `-wal` file beside it, so rows still in the WAL would be lost.
4. **Export** (add `--bindings bindings-snapshot.db` if you copied one):

    ```bash
    python3 relay-native/migrate/migrate.py export snapshot.db --out import.sql
    ```

    It prints every table with its row count, the tables it leaves out with the reason, and how many accounts already hold 100 live share links, the native relay's limit. It writes `import.sql`, `import.sql.manifest.json` and `import.sql.oauth-clients.json`.

    If the Go relay kept its OAuth database in a file of its own, the state database has no client registrations. Export them from a copy of the OAuth database instead, and use `clients.json` in step 6:

    ```bash
    python3 relay-native/migrate/oauth_clients.py oauth-snapshot.db --out clients.json
    ```

5. **Import and verify:**

    ```bash
    python3 relay-native/migrate/migrate.py import import.sql --remote --config relay-native/wrangler.jsonc
    python3 relay-native/migrate/migrate.py verify import.sql.manifest.json --remote --config relay-native/wrangler.jsonc
    ```

    Each prints the database it targets first. Verify must report that D1 holds every migrated row exactly. Import refuses a database that already holds rows. If it fails partway, empty the migrated tables and run it again:

    ```bash
    python3 relay-native/migrate/migrate.py clear --confirm my-relay --remote --config relay-native/wrangler.jsonc
    ```

6. **Import the client registrations**, if the export counted any:

    ```bash
    (cd relay-native && npx wrangler kv bulk put ../import.sql.oauth-clients.json --binding OAUTH_KV --remote)
    ```

7. **Move the hostname.** Delete its old DNS record first: a custom domain cannot replace a CNAME. Then, in `wrangler.jsonc`, add the route, check that `OAUTH_ISSUER` is that hostname's origin, remove `RELAY_HOLD`, and deploy.

### Going back

[Hold the native relay](#holding-the-relay), then rebuild a Go state database from D1. Give `reverse` the snapshot from step 3, since it reuses that snapshot's schema, and `--bindings-out` if D1 holds push bindings:

```bash
python3 relay-native/migrate/migrate.py reverse snapshot.db --out rollback.db --bindings-out rollback-bindings.db --remote --config relay-native/wrangler.jsonc
```

Start the Go relay on `rollback.db` with its old settings, including `REPOWIRE_RELAY_OAUTH_ISSUER`, and move the hostname back: remove the Worker's custom domain in the Cloudflare dashboard (deleting the route from `wrangler.jsonc` does not remove it), then restore the DNS record. Two things are left out on purpose:

- **Home machines.** Each account picks its home again when a daemon connects, rather than keeping one that may have gone stale.
- **OAuth grants and client registrations.** A grant in the snapshot may have been revoked since. Remote MCP clients register and sign in again. If the Go relay kept a separate OAuth database, start it with a new one for the same reason.

## Differences from the Go relay

The daemon protocol, the HTTP API, `/mcp` and the dashboard are the same, and `scripts/relay-conformance.py` checks that. Where the native relay differs on purpose, the difference is listed in [Cloudflare-native relay: intentional differences](relay.md#cloudflare-native-relay-intentional-differences).

## Upgrading

Upgrade the relay before its daemons. Check out the new tag, carrying over your edits to the top level of `wrangler.jsonc`: keep any binding or Durable Object migration the new version adds. Then apply new database migrations and deploy:

```bash
cd web && npm ci && npm run build && cd ..
cd relay-native
npm ci
npx wrangler d1 migrations apply RELAY_DB --remote
npx wrangler deploy
```

A deploy does not normally drop daemons: their sockets are held by hibernating Durable Objects, which pick up the new code when they next wake. An object that stays busy for five minutes after the deploy is reset onto the new code, so its daemons are dropped once and redial. Do not deploy with `--durable-objects-code-update-mode immediate`, which resets every running object at once.

## Related

- [Relay](relay.md)
- [Relay access](../use/features/relay-access.md)
- [Relay MCP](../reference/relay-mcp.md)
- [Configuration](../reference/configuration.md)
