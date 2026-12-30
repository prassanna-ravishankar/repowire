# Private Scout pilot

Run from this directory with uv. The offline rehearsal uses a fake peer and a
loopback redirect server. It needs cached dependencies and never reads the
owner config.

```sh
uv run --offline test_pilot.py -v
```

The following commands contact the production relay. Use them only for the
enabled pilot account. Discovery checks the hosted machine descriptor and
lists only Scout. Both other commands submit text to the provider and may
incur a charge.

```sh
uv run pilot.py list
uv run pilot.py smoke
printf '%s\n' 'What is the capital of Portugal?' | uv run pilot.py ask
```

Smoke sends a fixed arithmetic question. It checks that an answer settled,
acknowledges the matching push, reads the receipt, and repeats the identical
create request with the same ask ID. It requires identical settled receipts
and prints the ID for audit. This tests transport and replay, not mathematical
accuracy or billing. The ask command accepts up to 64,000 UTF-8 bytes on stdin
and prints the answer from readback even if the push was lost. Keep prompts
free of sensitive data. Treat model output as untrusted.

Each invocation uses a fresh temporary machine and install ID. It may appear
in machine listings while connected. The machine advertises no inbox, opens
no listening port, and never forwards traffic to a local daemon. Its ordinary
pilot peer belongs to circle `managed` and targets only `scout@managed`.
The relay key comes from `relay.api_key` in `~/.repowire/config.yaml`. The
only destination is `wss://relay.repowire.io/ws/relay` with TLS verification.
The client rejects alternate origins, disables proxies and blocks redirects.
It writes no credentials, prompts or session state to disk.

A failed request may have reached the provider. There is no automatic
reconnect or retry. Check the owner’s usage before repeating an uncertain
operation. A new invocation cannot read a previous machine’s receipt.
