# Repowire Remote privacy notice

**Draft for review only.** [Operator to supply address, effective date and private privacy contact.]

Prassanna Ravishankar operates Repowire Remote.

This notice covers the Repowire plugin at `https://relay.repowire.io/mcp`. Your OpenAI client sends tool arguments to the hosted relay. The relay reads and routes requests through a connection opened by the Repowire daemon on your machine. Results travel back through the relay to your client.

## What we process and why

- **Connecting your account.** To authenticate you and enforce permissions, the relay processes your browser session or relay key, app name and ID, redirect addresses, account and key identifiers, consent, scopes, grant IDs, tokens and timestamps. The app receives OAuth credentials. Keep your relay key out of chat.
- **Finding agents.** To show where you can send work, the relay returns machine IDs, capabilities and home selection. Agent listings can include names, IDs, groups, descriptions, status, model, backend, project and filesystem path. Even a path can reveal a username or confidential project.
- **Delivering work.** To route messages and retrieve results, the service processes the recipient, request ID, text, follow-ups, times, status, responder, closure reason and replies. The connection’s inbox can return original requests and reply previews. Full answers can include code or other information the agent can access. The relay passes requests and results between your client and your daemon. It does not write their text to its own storage.
- **Operating the relay.** To limit abuse, the relay counts new relay keys and device pairing attempts per IP address (an IPv6 address is grouped by its /64 network). Device pairing records keep the IP addresses of both devices. A refused relay key is logged with its key and account IDs and the caller’s network (IPv4 /24 or IPv6 /64). The relay writes one log line per request with the route pattern, method, status, outcome, duration and software version, plus the machine ID when a daemon connects. These lines never contain the full URL, and requests whose URL carries a secret are not logged. The relay also logs errors, including a failed tool call’s error, and the grant ID when it revokes a grant because a used refresh token was presented again. [Operator to confirm which request details the hosting platform's log service attaches to these lines and its retention.]

## Who receives information

Your OpenAI client receives tool results. The relay runs on Cloudflare (Workers, Durable Objects, D1, Workers KV and Workers Logs), which processes and stores the relay data described here. The selected machine and recipient agent receive messages. If work moves to another agent, follow-ups can reach that agent. Agents may send instructions, code and local context to their configured model providers or other tools and services. If your administrator enables routing evaluations, additional providers may process request and agent data even when you name a recipient. Check their permissions and data policies before sending work.

Public support issues are hosted by GitHub. Repowire’s hosted Managed agents are limited to a private operator pilot and are not reachable from other accounts, so no managed model service processes your plugin requests.

[Operator to identify authorized personnel, processing locations, transfer arrangements and any additional uses.]

## How long data lasts

| Data | Timing |
| --- | --- |
| Browser and app access | The consent prompt expires after 10 minutes. Approval sets a relay sign-in cookie, holding your relay key, for up to 30 days. Access tokens last 15 minutes. A connection ends 30 days after you approve it. Refreshing tokens does not extend it. |
| App registrations | A registered app’s record expires after 90 days and is renewed while the app keeps refreshing tokens. |
| Security records | Used refresh token hashes and individual grant revocations receive 30-day expiry times. Single-use consent records expire with the 10-minute prompt. Cleanup runs in batches on later activity, so expired rows can remain longer. |
| Account records | Records of rotated, expired or revoked relay keys, the time of any account-wide revocation, and your home machine’s ID and last-seen time are kept with no automatic expiry. |
| Abuse controls | A rate-limit counter is discarded once it has refilled. A pairing code expires after 5 minutes. Its record is deleted when a later pairing starts at least 24 hours after that. |
| Requests on your machine | The daemon normally tracks requests for 24 hours from creation. It can save open requests to disk and restore them after restart. Closing a request removes it from the open-request store on a successful update. Messages for an offline agent wait in the daemon’s queue for up to 24 hours, at most 100 per agent. |
| Local history | Defaults are 7 days for message content and 180 days for activity records. Cleanup runs at startup and on qualifying later writes. Live state, delayed cleanup and separate backups can extend storage. The pre-retention backup can remain indefinitely. |

[Operator to supply hosted log, platform backup and support data retention, and how account records are deleted on request.] Your client, agents and downstream services may keep independent copies under their own settings.

## Your choices

Read access covers discovery and this connection’s tracked requests. Messaging requires write access. Permissions cover all machines sharing the approved relay key. Decline consent if that scope is too broad.

Use [Connected apps](https://relay.repowire.io/oauth/connections) to disconnect an app. This blocks future access under that grant. Delivered tasks can continue and existing copies remain. Clear relay site data separately to remove the browser cookie.

On your machine, run `repowire status --check` to see the local policy. Administrators can adjust `retention.content_days` and `retention.records_days`. Zero disables that class’s age limit. Removing a record also removes its content. The request lifetime sets a minimum for both windows. Manage backups and agent histories separately.

For access, correction or deletion requests, contact [verified private channel]. [Operator and counsel to specify verification steps, scope, applicable rights, legal bases, exceptions and escalation options.] Never include credentials or private messages in a public issue.
