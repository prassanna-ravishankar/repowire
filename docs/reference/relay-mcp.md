# Relay MCP

The relay exposes a separate, authenticated Streamable HTTP MCP server at
`https://relay.repowire.io/mcp` when OAuth is enabled. It connects remote MCP
clients to existing local agents through the daemon's outbound WebSocket tunnel.
The daemon remains the routing and delivery authority. Its administrative,
localhost-only `/mcp` endpoint is still blocked by the tunnel.

## Connect

Update the local Repowire binary, restart its daemon when ongoing work permits,
and enable the relay with `repowire setup --relay`. Keep the intended agent and
its daemon running. A daemon with the `ask_pull_delivery` health capability is
required for tracked asks; an older daemon receives no task and returns an
update instruction.

Add the relay MCP URL in the client's remote MCP connection UI and choose OAuth.
The client opens the relay consent page. An existing relay browser login can be
reused; otherwise enter the relay secret **on that page**, then approve access.
The client receives separate OAuth credentials, never the relay secret.
The secret must be your daemon's own key (`relay.api_key`). A paired device's
key, such as the iOS app's, cannot approve access, whether entered on the page
or carried by a browser signed in with it.

In Claude Code, add the relay as an HTTP server named `repowire-remote`, then
sign in from `/mcp` or by asking Claude to authenticate it:

```bash
claude mcp add --transport http repowire-remote https://relay.repowire.io/mcp
```

## Skills

The relay serves four skills with its tools, through the MCP Skills extension
(`io.modelcontextprotocol/skills`, protocol revision 2026-07-28), so a client
needs no plugin for them:

| Skill | Use |
| --- | --- |
| `talk-to-agents` | Find agents, send questions or follow-ups, and retrieve replies |
| `delegate` | Hand a task to an existing agent and retrieve its completion report |
| `cross-agent-review` | Ask an agent for an independent code, PR or design review |
| `cross-agent-plan` | Ask an agent for an implementation plan or design critique |

A client names them `<server>:<skill>`: with the server added as
`repowire-remote`, Claude Code shows `repowire-remote:talk-to-agents`, and so
on. Claude Code needs v2.1.331 or later; see its
[MCP skills documentation](https://code.claude.com/docs/en/mcp.md#use-skills-from-mcp-servers)
for plan and setting requirements. The skills are the same for every user and
change only with a relay deploy. A client on the 2025 protocol revisions gets
the same tools and no skills.

The `repowire-remote` plugin below is being retired in favour of the served
skills. Its own MCP server is this relay, so a client that loads MCP skills
gets the served skills through it as well as the plugin's bundled copies, and
sees each skill twice. Uninstall the plugin and add the server as above. The
portable package is under `plugins/repowire-remote`, and Claude Code users
could install it with:

```text
/plugin marketplace add prassanna-ravishankar/repowire
/plugin install repowire-remote@repowire
```

Authenticate the plugin server in Claude Code's `/mcp` UI. Client installation,
authentication prompts, and write confirmations remain client-controlled.
For a self-hosted relay, replace the URL in the canonical `mcp.json` and run
`scripts/package-remote-plugin.py` to regenerate the Claude adapters.

The existing `repowire` plugin remains the local CLI/MCP skill pack. The remote
pack contains conversation, delegation, review, and planning skills that work
without local shell access. Both portable and Claude formats share its `skills/`
directory. Generated Claude JSON adapters are checked with:

```bash
python3 scripts/package-remote-plugin.py --check
claude plugin validate ./plugins/repowire-remote
```

## Tools

| Tool | Purpose | Required scope |
| --- | --- | --- |
| `machines()` | Connected machines: each one's `id`, what it can run, and which is home | `agents:read` |
| `peers(machine?, circle?)` | Online, addressable agents and their current work | `agents:read` |
| `send(machine?, to, message, expect_reply?)` | Send a message; with `expect_reply=true`, a request to wait on | `agents:write` |
| `wait(machine?, message_id, timeout_seconds?)` | Get a request's reply; optionally wait 0 to 20 seconds | `agents:read` |
| `inbox(machine?)` | This app connection's requests: open ones (`status: pending`), then recently answered or closed ones (`answered`, `closed`, with `reply_preview`, `close_reason` and `responder`), each newest first | `agents:read` |
| `reply(machine?, message_id, message)` | Add a follow-up to an open request this app sent | `agents:write` |

`machine` is optional on every tool. Left out, it is the home machine, or the
only machine online when no home is set. With no home and several machines
online the call is refused with their ids. A named or home machine that is
offline is an error; the relay never falls back to another machine. `to` is the
exact `peer_id` from `peers`; display names are not accepted. Permissions cover
all machines sharing the approved relay secret. Per-machine or per-agent grants
are not provided in this version.

`send` with `expect_reply=true` returns `machine`, `to`, `message_id`, and
`status: pending` once the daemon accepts it, not when the work is done. Save the
ids and call `wait`. A pending wait leaves the work running. A resolved request
can contain a reply, a decline, or a close reason without text; closure alone is
not proof of successful work. Without `expect_reply`, `send` returns the daemon's
actual delivery state, including queued delivery where applicable.

`reply` adds a follow-up to an open request: it reaches the agent now holding it,
and the request stays open, so `wait` still returns the answer. It needs a daemon
that advertises the `asker_follow_up` health capability; an older daemon receives
nothing and the tool says to update it. Another app connection's request is
refused.

If a send times out or its connection drops, delivery may already have happened.
Inspect `inbox` before considering a retry. It lists open requests and, from
a daemon that advertises `ask_answered_listing`, those answered or closed while
the daemon still holds them (about a day after they were sent, as long as
`wait` returns their full reply). An older daemon lists open requests only and
the result carries a `note` saying so. The list is bounded, open requests first,
and says `truncated` when it left some out. Absence is not evidence of
non-delivery. There is no automatic resend or
exactly-once guarantee. A request answered and closed takes no more replies;
start a new `send` that includes the prior context. Tools expose no spawn, kill,
shell, file-read, broadcast, or approval capability.

Requests live in the local daemon's in-memory ask tracker and follow its retention
rules. A daemon restart can lose them. OAuth refresh preserves the connection's
asker identity; a newly authorized grant receives a different identity and cannot
retrieve the old grant's replies. This version does not push unsolicited agent
messages into an idle ChatGPT conversation.

### Removed names

The names before #1017 (`list_machines`, `list_agents`, `ask_agent`,
`send_message`, `get_reply`, `list_requests`) were served for one release,
unlisted, and are now removed (#1113): a call by one is refused as an unknown
tool. Use `machines`, `peers`, `send` (with `expect_reply=true` for a reply),
`wait` and `inbox`. Machine rows no longer repeat `id` as `daemon_id`.

## OAuth contract

The implementation uses `go-oauth2/oauth2/v4` for authorization codes, PKCE,
exchange validation, expiry, and refresh rotation, backed by indexed, transactional SQLite
storage. MCP uses the official Go SDK in stateless JSON-response mode.

- Discovery: `/.well-known/oauth-protected-resource/mcp` (also the root metadata
  path) and `/.well-known/oauth-authorization-server`.
- Public-client dynamic registration: `POST /oauth/register`, with exact HTTPS
  redirect URIs (HTTP loopback callbacks allow a new ephemeral port, with all other components fixed), and
  `token_endpoint_auth_method: none`. Client registration is rate-limited.
- Authorization: `/oauth/authorize`, response type `code`, PKCE `S256` only,
  browser-bound consent, and `resource` equal to the canonical issuer plus `/mcp`.
- Token exchange: `POST /oauth/token` with URL-encoded parameters, including
  `client_id` and `resource`. Supports `authorization_code` and `refresh_token`.
- Scope: `agents:read` is required; add `agents:write` for messaging. Omitted scope
  defaults to read-only. Refresh may narrow scope; reconnect to add messaging access.
- Access tokens expire after 15 minutes. Refresh tokens rotate on every exchange.
  Grants have an absolute 30-day lifetime, after which consent is required again.
  Refresh works while local daemons are offline.
- Reusing a consumed refresh token revokes its entire grant, including all issued
  access tokens. Clients must serialize refresh requests. If a refresh response
  is lost after commit, reconnect rather than replaying the old refresh token.
- Revocation: `POST /oauth/revoke` with `client_id` and a token, or use
  `/oauth/connections` after signing in to the relay. Revocation rejects subsequent
  requests; it does not cancel tasks already delivered to an agent.
- Only credential hashes are persisted. Grants and token rotation commit before
  credentials are returned. OAuth database failures fail closed.

This version supports dynamic registration, not Client ID Metadata Document
fetching or confidential-client secrets. Use DCR when configuring the client.
Authorization codes expire after one minute; consent forms expire after ten.
OAuth errors and token responses are not cacheable, and tokens are never placed
in the MCP URL or plugin package.

The Cloudflare-native relay keeps this contract on Cloudflare's OAuth library (`workers-oauth-provider`), with the grant and replay checks above held in its D1 database so they apply at once everywhere. Its few differences, and the one-time sign-in again when the hosted relay moves to it, are listed in [Cloudflare-native relay: intentional differences](../operate/relay.md#cloudflare-native-relay-intentional-differences).

## Relay identity and migration

Relay secrets are bearer capabilities. The full secret's SHA-256 digest defines
its namespace; possession of that exact secret connects the browser, daemon,
and OAuth grants. First authorization requires a daemon with the matching secret
online. No external identity provider or email account is required.

Older relays derived fallback identities from the last eight characters. The
full-secret change prevents different secrets sharing that suffix from sharing a
namespace. Public key registration now always generates a fresh capability;
caller-supplied `user_id` cannot select an existing owner's identity or retrieve
its secret. Existing configured secrets keep working when daemons reconnect.
In-memory share links must be recreated after a relay restart as before.

## Self-hosting

Set both variables when starting `repowire advanced relay start`:

```bash
REPOWIRE_RELAY_OAUTH_ISSUER=https://relay.example.com \
REPOWIRE_RELAY_OAUTH_DB=/data/oauth.db \
repowire advanced relay start --host 0.0.0.0 --port 8000
```

The issuer must be a stable HTTPS origin. HTTP loopback origins are allowed for
local development. It is never derived from request Host or forwarded headers.
The database is bound to that issuer; changing it requires a new database and
new client authorization. Omit the issuer to leave relay MCP disabled.

Persist `/data` across container replacement and restrict database access. The
hosted relay runs in a Cloudflare Container, whose disk is wiped on each restart,
so Litestream streams its database to R2 and restores it at start
(`deploy/cloudflare/`). Run one relay process per database: live tunnel ownership
and the SQLite store are not a distributed service. Back up the database as sensitive
state. Losing it invalidates app registrations, grants, and refresh tokens.

The relay must be reachable by the MCP client, and the agent machine must maintain
its outbound relay connection. An offline machine produces a tool error; token
refresh itself does not depend on that machine being online.

Registration stores at most 4,096 unused clients with a 24-hour lifetime; the oldest
unused registration is evicted when full. Clients with an activated grant remain
registered for 90 days from their latest token exchange. If a cached registration
expires, the authorization error directs users to remove and re-add the connector. Total redirect URI text
is limited to 4 KiB per registration. Consent forms carry signed, browser-bound
state using Gorilla securecookie; merely opening a form writes no pending records.
Abandoned authorization codes and inactive grants expire after one minute.
Token checks perform indexed, read-only lookups. Expiry cleanup runs on writes.

Registration is rate-limited per IPv4 address or IPv6 /64 (five initial requests,
replenishing one per minute), with a separate global ceiling. The default
`REPOWIRE_RELAY_OAUTH_PROXY_MODE=direct` ignores forwarding headers.

For a relay run in a Cloudflare Container behind its own Worker, set
`REPOWIRE_RELAY_OAUTH_PROXY_MODE=cloudflare-worker` and
`REPOWIRE_RELAY_EDGE_SECRET` to a secret of at least 32 bytes that the Worker
also holds. The Worker sends it in `X-Repowire-Edge-Secret` with each request.
Only when that header matches does the relay take the caller's address from a
single `CF-Connecting-IP`; otherwise it uses the socket address. The relay
removes `X-Repowire-Edge-Secret` before any route runs, in every mode, so it is
never tunnelled to a daemon. On the daemon side, the relay client drops every header that
names a caller's address (`X-Forwarded-For`, `X-Forwarded-Proto`,
`X-Forwarded-Host`, `X-Real-IP`, `Forwarded`, `CF-Connecting-IP`,
`True-Client-IP`) before a tunnelled request reaches the local daemon, so no
daemon check reads an address the caller's side chose.

A proxy mode that is set but unusable stops the relay from starting, with or
without OAuth: an unknown mode, or `cloudflare-worker` without a secret of at least 32 printable ASCII characters
and no spaces. Falling back to socket addresses behind a proxy would put every
caller in one rate-limit bucket. With no mode set the relay uses `direct`.

The same setting decides the address for the new-key limit, pairing claims and
the network shown in refused-key logs.

The hosted relay runs in `cloudflare-worker` mode.
`gclb`, the Google load balancer mode, was removed on 2026-12-17. A relay still
configured with it starts anyway, logs a warning, and treats every caller's
network as unknown: all callers share one rate-limit bucket, and no pairing
claim shows as on the owner's network (`claim_ip` reads `unknown`). Unset the
setting and expose the relay directly.
Self-hosted defaults and local daemon MCP remain unchanged. Behind any other
proxy or load balancer the relay believes no forwarding header, so `direct` sees
only the proxy's address: every caller shares one registration and new-key
bucket, and every pairing claim shows as on the owner's network (the
`same_network` hint an owner reads before approving a device). Prefer exposing
the relay directly. These addresses never decide authentication or mesh
identity.
