# Repowire Remote privacy notice

**Draft for review only.** [Operator to supply legal name, address, effective date and private privacy contact.]

This notice covers the Repowire plugin at `https://relay.repowire.io/mcp`. Your OpenAI client sends tool arguments to the hosted relay. The relay reads and routes requests through a connection opened by the Repowire daemon on your machine. Results travel back through the relay to your client.

## What we process and why

- **Connecting your account.** To authenticate you and enforce permissions, the relay processes your browser session or relay key, app name and ID, redirect addresses, account and key identifiers, consent, scopes, grant IDs, tokens and timestamps. The app receives OAuth credentials. Keep your relay key out of chat.
- **Finding agents.** To show where you can send work, the relay returns machine IDs, capabilities and home selection. Agent listings can include names, IDs, groups, descriptions, status, model, backend, project and filesystem path. Even a path can reveal a username or confidential project.
- **Delivering work.** To route messages and retrieve results, the service processes the recipient, request ID, text, follow-ups, times, status, responder, closure reason and replies. The connection’s inbox can return original requests and reply previews. Full answers can include code or other information the agent can access.
- **Operating the relay.** The relay uses network information to limit abuse. Request logs can include route, method, status, outcome, duration, software version and a connecting daemon’s ID. The relay records security events to detect reused credentials. [Verify network identifiers, URLs, other fields, purposes, logging controls and support data before release.]

## Who receives information

Your OpenAI client receives tool results. The relay and its hosting infrastructure process requests. The selected machine and recipient agent receive messages. If work moves to another agent, follow-ups can reach that agent. Agents may send instructions, code and local context to their configured model providers or other tools and services. If your administrator enables routing evaluations, additional providers may process request and agent data even when you name a recipient. Check their permissions and data policies before sending work.

[Identify actual infrastructure and support providers, authorized personnel, processing locations, transfer arrangements and any additional uses. Confirm whether any managed model service is involved.]

## How long data lasts

| Data | Timing |
| --- | --- |
| Browser and app access | The consent prompt expires after 10 minutes. Approval sets a relay sign-in cookie for up to 30 days. Access tokens last 15 minutes. The relay configures a 30-day refresh lifetime. |
| Security records | Used refresh token hashes and individual grant revocations receive 30-day expiry times. Cleanup runs in batches on later activity, so expired rows can remain longer. |
| Requests on your machine | The daemon normally tracks requests for 24 hours from creation. It can save open requests to disk and restore them after restart. Closing a request removes it from the open-request store on a successful update. |
| Local history | Defaults are 7 days for message content and 180 days for activity records. Cleanup runs at startup and on qualifying later writes. Live state, delayed cleanup and separate backups can extend storage. The pre-retention backup can remain indefinitely. |

[Supply actual hosted retention and deletion timelines for account, client, grant, security, routing, content, log, backup and support data. Confirm maximum grant lifetime and exceptions.] Your client, agents and downstream services may keep independent copies under their own settings.

## Your choices

Read access covers discovery and this connection’s tracked requests. Messaging requires write access. Permissions cover all machines sharing the approved relay key. Decline consent if that scope is too broad.

Use [Connected apps](https://relay.repowire.io/oauth/connections) to disconnect an app. This blocks future access under that grant. Delivered tasks can continue and existing copies remain. Clear relay site data separately to remove the browser cookie.

On your machine, run `repowire status --check` to see the local policy. Administrators can adjust `retention.content_days` and `retention.records_days`. Zero disables that class’s age limit. Removing a record also removes its content. The request lifetime sets a minimum for both windows. Manage backups and agent histories separately.

For access, correction or deletion requests, contact [verified private channel]. [Specify verification steps, scope, applicable rights, legal bases, exceptions and escalation options.] Never include credentials or private messages in a public issue.
