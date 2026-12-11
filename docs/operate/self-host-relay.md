# Self-hosting the relay

!!! warning "Unsupported"
    The hosted relay at `relay.repowire.io` is the supported way to use the relay. Self-hosting is documented so you can run the same code in your own Cloudflare account, but it comes with no support: no compatibility promise across releases, no migration help, and no help with your account, limits or billing. Issues that only reproduce on a self-hosted relay may be closed.

The relay (`relay-native/`) is a Cloudflare Worker with Durable Objects and a D1 database. Self-hosting deploys that Worker to your own Cloudflare account with `wrangler`. Nothing else runs it: there is no container image or Helm chart for it.

## What you need

- A Cloudflare account. The free plan runs the relay (its Durable Objects use SQLite storage) within the free plan's daily request limits; a relay with several busy daemons may need Workers Paid.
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

3. Rename the Worker and create its database. In `wrangler.jsonc`, set `name` to your Worker's name and `d1_databases[0].database_name` to your database's name. Then create the database and copy the `database_id` it prints into `d1_databases[0].database_id`:

    ```bash
    npx wrangler d1 create <database-name>
    ```

4. Create the tables:

    ```bash
    npx wrangler d1 migrations apply RELAY_DB --remote
    ```

5. Deploy:

    ```bash
    npx wrangler deploy
    ```

    The Worker answers at `https://<name>.<your-subdomain>.workers.dev`. To serve it on your own domain, add a route or custom domain in `wrangler.jsonc` (see Cloudflare's Workers routes documentation).

6. Check it:

    ```bash
    curl https://<your-relay-host>/health
    ```

## Point the daemons at it

On each machine, set the relay URL in `~/.repowire/config.yaml` and restart the daemon:

```yaml
relay:
  enabled: true
  url: wss://<your-relay-host>
```

```bash
repowire daemon restart
```

The daemon generates its relay key (`relay.api_key`) on first run, as it does with the hosted relay. That key works on your relay as is: there is nothing to register or insert into the database. `curl -s http://127.0.0.1:8377/health | jq .relay` shows `status: connected` once the tunnel is up. Sign in to `https://<your-relay-host>/` with the key from `relay.api_key`.

## Upgrading

Upgrade the relay before its daemons. From the new tag, apply any new migrations and deploy:

```bash
cd relay-native
npm ci
npx wrangler d1 migrations apply RELAY_DB --remote
npx wrangler deploy
```

A deploy does not drop connected daemons: their sockets are held by hibernating Durable Objects, which pick up the new code on their next message.

## Related

- [Relay](relay.md)
- [Relay access](../use/features/relay-access.md)
- [Configuration](../reference/configuration.md)
