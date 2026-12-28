# Repowire Remote privacy notice

Effective 28 December 2026

Prassanna Ravishankar operates Repowire Remote from the United Kingdom and is the controller for the personal data described here. Email [support@repowire.io](mailto:support@repowire.io).

## Scope

This notice covers the Repowire Remote plugin, including the MCP endpoint at `https://relay.repowire.io/mcp`, the relay’s sign-in, consent and [Connected apps](https://relay.repowire.io/oauth/connections) pages, and support requests about the plugin. It does not cover self-hosted relays, Repowire’s hosted Managed agents, or the Repowire daemon and agents on your machines, which you or your administrator control.

Your OpenAI client sends tool arguments to the hosted relay. The relay routes requests through a connection opened by the Repowire daemon on your machine. Results travel back through the relay to your client.

## What we process and why

- **Connecting your account.** To authenticate you and enforce permissions, the relay processes your browser session or relay key, app name and ID, redirect addresses, account and key identifiers, consent, scopes, grant IDs, tokens and timestamps. The app receives OAuth credentials. Keep your relay key out of chat.
- **Finding agents.** To show where you can send work, the relay returns machine IDs, capabilities and home selection. Agent listings can include names, IDs, groups, descriptions, status, model, backend, project and filesystem path. Even a path can reveal a username or confidential project.
- **Delivering work.** To route messages and retrieve results, the service processes the recipient, request ID, text, follow-ups, times, status, responder, closure reason and replies. The connection’s inbox can return original requests and reply previews. Full answers can include code or other information the agent can access. The relay passes requests and results between your client and your daemon and does not save their text in its databases. Error logs can include parts of a failed request’s error.
- **Operating the relay.** To limit abuse, the relay counts new relay keys and device pairing attempts per IP address (an IPv6 address is grouped by its /64 network). Device pairing records keep the IP addresses of both devices. A refused relay key is logged with its key and account IDs and the caller’s network (IPv4 /24 or IPv6 /64). The relay writes a log line for most requests with the route pattern, method, status, outcome, duration and software version, plus the machine ID when a daemon connects. It omits that line when the request URL carries a secret. Cloudflare’s logging service can attach details of the request being handled, such as its URL, to log lines. The relay also logs errors and the grant ID when it revokes a grant because a used refresh token was presented again.
- **Support.** To answer you, we process your email address, the content of your message and anything you attach.

We process connection, discovery and delivery data to provide the service you request under our [terms](terms.md). We rely on legitimate interests to protect the relay, prevent abuse and answer support requests.

## Who receives information

Your OpenAI client receives tool results. The relay runs on Cloudflare (Workers, Durable Objects, D1, Workers KV and Workers Logs), which processes and stores the relay data described here. Email to support@repowire.io passes through Cloudflare Email Routing and is delivered to a Google mailbox. Public support issues are hosted by GitHub.

The selected machine and recipient agent receive messages. If work moves to another agent, follow-ups can reach that agent. Agents may send instructions, code and local context to their configured model providers or other tools and services. If your administrator enables routing evaluations, additional providers may process request and agent data even when you name a recipient. Check their permissions and data policies before sending work. Repowire’s hosted Managed agents are limited to a private operator pilot and are not reachable from other accounts.

Cloudflare and Google may process information outside the UK, including in the US. Their published safeguards include the UK extension to the EU–US Data Privacy Framework for covered transfers and contractual safeguards where applicable. See [Cloudflare’s data processing terms](https://www.cloudflare.com/cloudflare-customer-dpa/) and [Google’s transfer information](https://policies.google.com/privacy/frameworks). Contact us to ask which safeguards apply or to request a copy.

## How long data lasts

| Data | Timing |
| --- | --- |
| Browser and app access | The consent prompt expires after 10 minutes. Approval sets a relay sign-in cookie, holding your relay key, for up to 30 days. Access tokens last 15 minutes. A connection ends 30 days after you approve it. Refreshing tokens does not extend it. |
| App registrations | A registered app’s record expires after 90 days and is renewed while the app keeps refreshing tokens. |
| Security records | Used refresh token hashes and individual grant revocations receive 30-day expiry times. Single-use consent records expire with the 10-minute prompt. Cleanup runs in batches on later activity, so expired rows can remain longer. |
| Account records | Records of rotated, expired or revoked relay keys, the time of any account-wide revocation, and your home machine’s ID and last-seen time have no automatic expiry. |
| Abuse controls | A rate-limit counter is discarded once it has refilled. A pairing code expires after 5 minutes. Its record is deleted when a later pairing starts at least 24 hours after that. |
| Relay logs | Cloudflare Workers Logs keeps log lines for up to 7 days. |
| Recovery copies | Cloudflare keeps restore history for the relay’s D1 database and Durable Objects. Deleted or expired relay data can remain restorable for up to 30 days. Deletions in Workers KV can take a minute or more to reach every Cloudflare location. |
| Support email | The support mailbox has no automatic expiry for closed requests. Messages and attachments remain until manually deleted. You can request deletion by email. |
| Requests on your machine | The daemon normally tracks requests for 24 hours from creation. It can save open requests to disk and restore them after restart. Closing a request removes it from the open-request store on a successful update. Messages for an offline agent wait in the daemon’s queue for up to 24 hours, at most 100 per agent. |
| Local history | Defaults are 7 days for message content and 180 days for activity records. Cleanup runs at startup and on qualifying later writes. Live state, delayed cleanup and separate backups can extend storage. The pre-retention backup can remain indefinitely. |

Your client, agents and downstream services may keep independent copies under their own settings.

## Your choices

Read access covers discovery and this connection’s tracked requests. Messaging requires write access. Permissions cover all machines sharing the approved relay key. Decline consent if that scope is too broad.

Use [Connected apps](https://relay.repowire.io/oauth/connections) to disconnect an app. This blocks future access under that grant. Delivered tasks can continue and existing copies remain. Clear relay site data separately to remove the browser cookie.

On your machine, run `repowire status --check` to see the local policy. Administrators can adjust `retention.content_days` and `retention.records_days`. Zero disables that class’s age limit. Removing a record also removes its content. The request lifetime sets a minimum for both windows. Manage backups and agent histories separately.

## Your rights

Under UK data protection law you can ask for access to, correction or deletion of your personal data, ask us to restrict or stop processing it, and ask for a copy in a portable format. Some rights apply only in certain circumstances. Email [support@repowire.io](mailto:support@repowire.io) and never include credentials or private messages. We may ask for information to confirm your identity before acting. Requests are free unless they are manifestly unfounded or excessive.

Plugin authorization uses a relay key. We may ask you to demonstrate control of a connected machine. Never email your key. We cannot delete copies held by your OpenAI client, your machines, your agents or their providers.

If you have a concern about how we handle your data, contact us first. We will acknowledge a complaint within 30 days. You can also [complain to the UK data protection regulator](https://ico.org.uk/make-a-complaint/).
