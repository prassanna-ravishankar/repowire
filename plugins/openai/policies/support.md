# Repowire Remote support

**Draft for review only.** [Operator to confirm monitoring of the support inbox before release.]

Prassanna Ravishankar operates Repowire Remote from the United Kingdom. This page covers the Repowire Remote plugin and the hosted relay it uses.

For general bugs, use [GitHub Issues](https://github.com/prassanna-ravishankar/repowire/issues). Anyone can read a public issue. Include the client, daemon version, tool name, approximate time with time zone, sanitized error and steps using sample data.

For security concerns, private troubleshooting or privacy requests, email [support@repowire.io](mailto:support@repowire.io). Mail to this address passes through Cloudflare Email Routing to a Google mailbox. We read support email as time allows and cannot promise a response time. Never send keys, tokens, cookies or authorization links. Keep prompts, replies, paths, machine IDs, screenshots and raw logs out of public reports.

## Connection problems

1. On the intended machine, check `repowire status --check`. If relay access is missing, review your organization’s rules before enabling it with `repowire setup --relay`. Keep the daemon and agent online.
2. Connect via OAuth. Only use the relay’s own sign-in page at `https://relay.repowire.io` for authentication. A paired device key cannot approve an app. Review the requested access across all machines sharing the key.
3. List machines, then list peers on the intended machine. Choose the exact peer ID. If messaging is unavailable, check write access. Update older daemons if tracked requests or follow-ups are unsupported.

## Missing or delayed answers

Check `inbox` on the same connection and machine. Use `wait` with the message ID for the full result. A pending result means you can check again. A closed request may have ended without an answer. Use `reply` only on an open request.

A timeout can mean the agent already received the task. Lists can be incomplete, and one-way messages do not create tracked requests. Confirm delivery with the recipient before resending. A newly authorized connection cannot recover the old connection’s replies.

## Stop access

Sign in to [Connected apps](https://relay.repowire.io/oauth/connections), find the app and select **Disconnect**. If you suspect exposure, also contact your administrator to secure the affected credentials and check outstanding work. Disconnecting leaves delivered tasks and saved copies in place. See the [privacy notice](privacy.md) for retention and deletion options.
