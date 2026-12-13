# Self-hosting the relay

!!! warning "Unsupported"
    The hosted relay at `relay.repowire.io` is the supported way to use the relay. Self-hosting is documented so you can run the same code in your own Cloudflare account, but it comes with no support: no compatibility promise across releases, no migration help, and no help with your account, limits or billing. Issues that only reproduce on a self-hosted relay may be closed.

The relay (`relay-native/`) is a Cloudflare Worker with Durable Objects and a D1 database. Self-hosting deploys that Worker to your own Cloudflare account with `wrangler`. There is no container image or Helm chart for it.

The examples below use `relay.example.com` as the relay's hostname and `my-relay` as the Worker's and database's name. Replace both with your own.

## What it runs on

Everything the relay uses is declared in `relay-native/wrangler.jsonc`, except the D1 database and the KV namespace, which you create once:

| Resource | Binding | What it holds |
|---|---|---|
| Worker | | The relay: the tunnel, the HTTP API, `/mcp`, and the dashboard. |
| Static assets | `ASSETS` | The dashboard, built from `web/` into `web/out`. |
| Durable Object `Tenant` | `TENANT` | One object per account: its connected daemons, home machine and in-flight requests. |
| Durable Object `Limiter` | `LIMITER` | Abuse limits, one object per client network. |
| Durable Object `Bell` | `BELL` | Wakes a pairing's waiting requests, one object per pairing. |
| D1 database | `RELAY_DB` | Relay keys, pairings, share links and push bindings, and the OAuth revocations that must hold at once. Its tables are the files in `relay-native/migrations/`. |
| KV namespace | `OAUTH_KV` | Remote MCP sign-in: registered apps, grants and tokens (Cloudflare's `workers-oauth-provider`). |

All three Durable Object classes use SQLite storage, which the free plan supports. A `wrangler deploy` creates them from the `migrations` list in `wrangler.jsonc`; you do not create them by hand. The relay needs no R2 bucket or queue.

## What you need

- A Cloudflare account. The free plan runs the relay within its daily request limits; a relay with several busy daemons may need Workers Paid.
- Node.js 22 and npm.
- A clone of the repository at the tag that matches your daemons (`git checkout v0.X.Y`). Run the relay and the daemons from the same release.

## Deploy

1. Build the dashboard, which the Worker serves as static assets:

    ```bash
    cd web && npm ci && npm run build && cd ..
    ```

2. Install the Worker's dependencies and sign in to Cloudflare:

    ```bash
    cd relay-native
    npm ci
    npx wrangler login
    ```

3. Create the database and the KV namespace:

    ```bash
    npx wrangler d1 create my-relay
    npx wrangler kv namespace create my-relay-oauth
    ```

    In `wrangler.jsonc`, set `name` to `my-relay`, set `d1_databases[0].database_name` to `my-relay`, and copy the `database_id` the first command printed into `d1_databases[0].database_id` and the `id` the second printed into `kv_namespaces[0].id`.

4. Create the tables:

    ```bash
    npx wrangler d1 migrations apply RELAY_DB --remote
    ```

5. Set the relay's public origin (see [Settings](#settings)). In `wrangler.jsonc`, add:

    ```jsonc
    "vars": { "OAUTH_ISSUER": "https://relay.example.com" }
    ```

    Then give remote MCP sign-in its secret:

    ```bash
    openssl rand -hex 32 | npx wrangler secret put OAUTH_KEY
    ```

6. Deploy:

    ```bash
    npx wrangler deploy
    ```

    The deploy also builds the MCP server module (`node build-mcp.mjs`, wrangler's `build.command`), which the Worker loads on the first `/mcp` call; a deploy that cannot build it fails instead of shipping without it.

    The Worker answers at `https://my-relay.<your-subdomain>.workers.dev`. To serve it on your own domain, add a custom domain in `wrangler.jsonc` (`"routes": [{ "pattern": "relay.example.com", "custom_domain": true }]`) and deploy again.

7. Check it:

    ```bash
    curl https://relay.example.com/health
    ```

## Settings

The relay reads these from the Worker's environment. Set plain values under `vars` in `wrangler.jsonc`, and the APNs key with `npx wrangler secret put APNS_KEY`.

| Name | Kind | Meaning |
|---|---|---|
| `OAUTH_ISSUER` | var | The relay's public origin, `https://relay.example.com`, with no trailing slash. Remote MCP clients sign in against it, and `/mcp` and the OAuth consent page refuse a browser request from any other origin. Leave it unset and remote MCP refuses every browser origin. It matches the Go relay's `REPOWIRE_RELAY_OAUTH_ISSUER`. |
| `OAUTH_KEY` | secret | Signs the consent page's pending request and keys the ids the OAuth store files grants under. Without it, remote MCP sign-in answers `503`. To change it, see below. |
| `APNS_KEY` | secret | Push notifications: the `.p8` key from Apple, as PEM or as its base64 body on one line. |
| `APNS_TEAM_ID`, `APNS_KEY_ID`, `APNS_TOPIC` | var | Push notifications: the Apple team, the key's id, and the app's bundle id. |
| `RELAY_HOLD` | var | `"1"` holds the relay: every new HTTP request and daemon dial gets `503` with `Retry-After: 30`. Use it while you copy data in or out. <!-- TODO(hold): state what happens to daemons already connected once the hold's socket behaviour is settled; a deploy only resets busy objects. --> |
| `MCP_TEST_AUTH` | var | Development and CI only. Never set it on a deployed relay: with any non-loopback `OAUTH_ISSUER`, every MCP request is refused with `500`. |

Push is off unless all four `APNS_*` values are set. If only some are set, push requests are refused with `push is misconfigured on this relay`, naming the four it needs. An APNs key only signs pushes for apps in its own Apple team, so a self-hosted relay cannot push to the published Repowire iOS app. Leave push off unless you build the app under your own team.

To change `OAUTH_KEY`, end every OAuth grant first: a new key files grants under new ids, so the old grants could no longer be listed or revoked by account. One row in D1 refuses every grant approved before it, then the new secret takes over, and every remote MCP client signs in again:

```bash
npx wrangler d1 execute RELAY_DB --remote --command "INSERT INTO oauth_tenant_revoked(tenant,at) VALUES('*', $(date +%s)000) ON CONFLICT(tenant) DO UPDATE SET at=excluded.at"
openssl rand -hex 32 | npx wrangler secret put OAUTH_KEY
```

## Point the daemons at it

On each machine, set the relay URL in `~/.repowire/config.yaml` and restart the daemon:

```yaml
relay:
  enabled: true
  url: wss://relay.example.com
```

```bash
repowire daemon restart
```

The daemon generates its relay key (`relay.api_key`) on first run, as it does with the hosted relay. That key works on your relay as is: there is nothing to register or insert into the database. `curl -s http://127.0.0.1:8377/health | jq .relay` shows `status: connected` once the tunnel is up. Sign in to `https://relay.example.com/` with the key from `relay.api_key`.

For remote MCP, use `https://relay.example.com/mcp` in place of the hosted URL; see [Relay MCP](../reference/relay-mcp.md).

## Who can use it

Like the hosted relay, a self-hosted relay accepts any well-formed relay key. Each key is its own account, isolated from the others, so nobody can see your machines without your key. But anyone who finds the URL can connect daemons of their own, and their traffic counts against your Cloudflare account's limits and bill. The relay bounds what one account can store (see [Differences from the Go relay](#differences-from-the-go-relay)), not how many accounts there are.

The relay has no allowlist of keys. To restrict who reaches it, do it in Cloudflare:

- Serve the relay on a custom domain in your own zone, and set `"workers_dev": false` and `"preview_urls": false` in `wrangler.jsonc` so the `workers.dev` and preview URLs stop answering.
- Add a WAF custom rule on that hostname, for example one that blocks every source address outside your own networks. A phone on mobile data changes address, so an address rule also locks out the iOS app and the dashboard away from home.

Cloudflare Access does not fit in front of the whole relay: it admits a signed-in browser or a request carrying a service token, and daemons and the iOS app send neither.

## Moving from the Go relay

If you run the Go relay (`repowire advanced relay start`), `relay-native/migrate/migrate.py` copies its state into the native relay's D1 database, and back. Keys, rotations, home machines, pairings, paired devices, share links and push bindings carry over, so daemons, signed-in browsers and paired phones keep working with the keys they hold.

OAuth grants do not carry over: each remote MCP client signs in again once after the switch.

The tool needs Python 3 (standard library only; the examples run it with `uv`), and runs `wrangler` from `relay-native/`, so `wrangler.jsonc` must already name your database. It refuses to import into a database that holds rows, and every file it writes is readable only by you: they hold key hashes, pairing hashes and push tokens.

1. **Deploy the native relay** as above, on its own `workers.dev` URL, with its tables created and empty. Do not move your hostname yet.

    !!! warning "Send it nothing until verify passes"
        Until step 5's verify passes, send no request at all to the native relay: no daemon, no browser, not even a `curl` of `/health`. Each account reads its imported home machine once, the first time a request reaches it. If that happens before the import, it never picks up its home.
2. **Stop the Go relay.** From here nothing writes its database. Daemons lose the relay until step 6.
3. **Take a consistent copy** of its state database (`REPOWIRE_RELAY_STATE_DB`), and of its push bindings database (`REPOWIRE_RELAY_APNS_BINDINGS_DB`) if push was on. With the relay stopped, `sqlite3 state.db ".backup snapshot.db"` makes one; if it is replicated with Litestream, use `litestream restore`. Do not copy the live file: `migrate.py` opens the copy read-only and ignores any `-wal` file beside it, so rows still in the WAL would be lost.
4. **Export** (add `--bindings bindings-snapshot.db` if you copied one):

    ```bash
    uv run python relay-native/migrate/migrate.py export snapshot.db --out import.sql
    ```

    It prints every table with its row count, and the tables it leaves out with the reason.

5. **Import and verify:**

    ```bash
    uv run python relay-native/migrate/migrate.py import import.sql --remote
    uv run python relay-native/migrate/migrate.py verify import.sql.manifest.json --remote
    ```

    Verify must report that D1 holds every migrated row exactly. If import fails partway, delete the rows it wrote and run it again.

6. **Move the hostname** to the Worker (the custom domain above). Set `OAUTH_ISSUER` to the hostname's origin in the same deploy: until it matches, remote MCP clients and the OAuth consent page are refused with `403`. Dashboard sign-in checks the page's own origin, so it is not affected.

To go back, hold the native relay (`RELAY_HOLD="1"`), then rebuild a Go state database from D1 with `reverse`. Give it the snapshot from step 3, since it reuses that snapshot's schema:

```bash
uv run python relay-native/migrate/migrate.py reverse snapshot.db --out rollback.db [--bindings-out rollback-bindings.db] --remote
```

Start the Go relay on `rollback.db` with its old settings unchanged, including `REPOWIRE_RELAY_OAUTH_ISSUER`, and move the hostname back. `reverse` leaves home machines out on purpose, so each account picks its home again the first time a daemon connects, rather than keeping a home that may have gone stale. OAuth grants do not come back either, so remote MCP clients sign in again after a rollback too.

## Differences from the Go relay

The native relay answers as the Go relay does: the daemon protocol, the HTTP API, `/mcp` and the dashboard are the same, and `scripts/relay-conformance.py` checks that against both. Where it differs on purpose, the difference is listed in [Cloudflare-native relay: intentional differences](relay.md#cloudflare-native-relay-intentional-differences).

## Upgrading

Upgrade the relay before its daemons. From the new tag, apply any new migrations and deploy:

```bash
cd web && npm ci && npm run build && cd ..
cd relay-native
npm ci
npx wrangler d1 migrations apply RELAY_DB --remote
npx wrangler deploy
```

Daemons on an idle account stay connected through a deploy: their sockets are held by hibernating Durable Objects, which pick up the new code when they next wake. An account whose object is busy and does not hibernate within five minutes of the deploy is reset onto the new code, so its daemons are dropped once and redial. Do not deploy with `--durable-objects-code-update-mode immediate`: it resets every busy object at once and drops all of their daemons together.

## Related

- [Relay](relay.md)
- [Relay access](../use/features/relay-access.md)
- [Relay MCP](../reference/relay-mcp.md)
- [Configuration](../reference/configuration.md)
