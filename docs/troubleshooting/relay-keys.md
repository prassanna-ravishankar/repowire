# Relay key rotation

The daemon authenticates to the relay with the key in `~/.repowire/config.yaml` under `relay.api_key`. `repowire setup --relay` generates it the first time. The key is the tenant: whoever holds it reaches every machine connected with it, through the relay tunnel.

## Rotating the key

```bash
repowire advanced relay rotate-key --out-file ~/new-relay-key
```

The relay mints a new key under the same tenant, so your machines, conversations and push notifications stay where they are. The command:

1. saves the new key to `config.yaml`, and with `--out-file` to a new file (mode 0600) you can move into a password manager and then delete;
2. tells the running daemon to reconnect with it, with no restart;
3. prints only the new key's last four characters, never the key;
4. revokes the old key once the daemon holds the new one, and closes whatever still uses it;
5. lists the phones registered for push on this daemon. A rotation keeps them, so check for one you don't recognise:

```text
2 phone(s) registered for push on this daemon keep getting notifications after a rotation. Remove one you don't recognise with DELETE /push/devices/{token}:
  iPhone (production), last registered 2026-12-08T10:00:00Z, token 3f9a…
  (no name) (sandbox), last registered 2026-12-01T09:00:00Z, token 81c2…
```

"Last registered" is refreshed each time the app starts. Nothing is removed for you. Each daemon keeps its own push registrations, so the list covers only the machine you run the command on: on every other machine of this key, check its `GET /push/devices` too.

Then give the new key to everything else that used the old one:

- **Each other machine on this key:** put the new key in its `relay.api_key`, then `repowire daemon restart`.
- **A paired iOS app** (`repowire advanced relay pair`) keeps its own key and needs nothing; `rotate-key` lists the paired phones, and `--revoke-devices` signs them out too.
- **An iOS app set up by pasting the key:** Settings, Replace key, then paste the new key; once the old key is refused, the banner's **Enter a new key** opens the same sheet ([iOS app](../use/features/ios-app.md#replacing-the-key)). The relay, conversations and push stay. The app has no way to pick it up by itself: anything that handed out the new key to a holder of the old one would hand it to whoever leaked it.
- **The dashboard:** sign in again with the new key.

A daemon still on the old key logs that its key expired or was revoked, and stays off the relay until it has the new one.

If the daemon cannot take the new key, the old one is left working, or this machine would be cut off. It ends by itself an hour later. Restart the daemon, then end it at once with `rotate-key --end-overlap`.

### Moving several machines: `--overlap`

To keep the other machines connected while you move them, keep the old key working beside the new one for a while, up to 24 hours:

```bash
repowire advanced relay rotate-key --overlap 2h --out-file ~/new-relay-key
```

Durations are written as `30m`, `2h` or `1h30m`. When the overlap ends, the relay refuses the old key and closes whatever still uses it. Once every machine has the new key, end it sooner:

```bash
repowire advanced relay rotate-key --end-overlap
```

`--end-overlap` revokes every old key still working beside the key in `config.yaml`, which must be the new one. It makes no new key. A relay from before `--overlap` keeps its own 24-hour overlap, and the command says so.

`--now`, which used to ask for the immediate revoke, is now the default and is kept as a hidden alias for one release.

Share links and OAuth grants made under the old key are revoked, so remote MCP clients (such as a claude.ai connector) ask for consent again. Keep them with `--keep-shares`.

## Key compromised

If the key was exposed (committed to a public repo, pasted in a screenshot), rotate without `--overlap`:

```bash
repowire advanced relay rotate-key --out-file ~/new-relay-key
```

The old key is revoked as soon as this daemon holds the new one, and its other connections are closed at once. Phones registered for push stay bound to your relay account, not the key, so a phone someone registered with the leaked key keeps getting notifications: remove any phone in the command's push list that you don't know (`DELETE /push/devices/{token}` on the daemon, as in [the iOS app page](../use/features/ios-app.md)). If the daemon could not take the new key, the old one is left working for at most an hour (otherwise this machine would be cut off): restart the daemon and run `rotate-key --end-overlap`.

The relay terminates TLS and reads the tunneled HTTP requests and responses it routes. It does not carry traffic between daemons. The dashboard tunnel exposes your local HTTP API to anyone authenticated with the key, on every machine connected with it.

## Is anything still using the old key?

The relay logs each request that carries a rotated or revoked key, with its tenant, key id, route and the caller's network, never the key: `relay: refused a revoked key: …`. On the hosted relay these lines are what the operator checks after a rotation. On a self-hosted relay, grep its log for `refused a revoked key` or `refused an expired key`. A line from a network that isn't yours means someone else holds the old key: the rotation has already shut them out, so check the push devices listed above.

## When something goes wrong

- **The key comes from the environment** (`REPOWIRE_RELAY__API_KEY` or `REPOWIRE_API_KEY`): `rotate-key` refuses, since it cannot save the new key there. Rotate where the variable is set.
- **`config.yaml` cannot be written after the relay minted the key:** the key is in the `--out-file` if you gave one. With neither saved, the command prints the key once, because the old key is about to end: put it in `relay.api_key` straight away.
- **409 "this key was rotated":** a key in its overlap cannot rotate again. Rotate its successor, the one in `config.yaml`.

## Self-hosted relay

A self-hosted relay (`repowire advanced relay start`) rotates the same way, but only with a state file: `REPOWIRE_RELAY_STATE_DB`, or the OAuth database. A relay without one answers 503, because a restart would forget the rotation, the old key would work again and the new key would start an empty tenant.

## See also

- [Relay access](../use/features/relay-access.md): what the relay does and how the tunnel works.
- [Operate: relay](../operate/relay.md): the key table, limits and storage.
- [Security posture](../operate/security.md): what the relay can and can't see.
