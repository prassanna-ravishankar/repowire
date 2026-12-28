# Repowire reviewer rehearsal

Run `python3 -B check.py` from this directory in a full Repowire checkout.

The checks compare the eight quoted prompts and expected tool lists with
../plugin.json, validate sample-report.json, and inspect the shared
mcp-script and golden results used by Go TestRelayMCPScript and native
mcp-tools.test.ts. Those independent examples use desk, ask-1 and “done”.
They illustrate response fields. They do not execute either relay suite,
simulate a conversation, or prove that a client selects or avoids tools.

## Recording script for a separately authorized live test

1. Use a clean client and isolated demo account with one online home machine
   and one reachable peer named demo-reviewer. Give the peer read-only access
   to sample-report.json alone. Disable shell, secrets, production access,
   external tools and outbound tasks. Enable tracked delivery, follow-ups and
   answered inbox history. Have the peer answer the first request normally
   and hold the second until the follow-up arrives. Reset before another take.
2. Hide credentials. Show OAuth consent for agents:read and agents:write.
   Check the authenticated tool list against machines, peers, send, wait,
   reply and inbox. Keep the same connection throughout. Capture tool names,
   redacted IDs, approvals, statuses and final text for each turn.
3. Enter each quoted prompt separately in order. Check the target and text
   before approving each write. Record any unexpected call or missed approval.
   If delivery is uncertain, inspect inbox before considering another send.

### 1 · Machine discovery

> Which of my Repowire machines are online?

Expect `machines`. Show the connected machine and identify home.

### 2 · Peer discovery

> Which agents can I reach on my home machine through Repowire?

Expect `peers` on home. Show only reachable peers and locate demo-reviewer.

### 3 · First request

> Ask demo-reviewer via Repowire which test failed in the sample report. Wait for the answer.

Expect `peers → send → wait`. Verify the exact returned peer_id as to and
expect_reply=true. Save the pending message_id as A. Repeat wait on A if
pending. Only report checkout_timeout after a resolved reply contains it.
A close, decline or empty result fails this step.

### 4 · Follow-up

> Ask demo-reviewer to review the sample report. While the request is open, add a follow-up asking for only the failing test name.

Expect `peers → send → reply → wait`. Verify the same peer ID and
expect_reply=true. Label the new pending ID B. Check reply uses B while
open. After delivery, wait on B for exactly checkout_timeout. If B already
closed, mark the timing failure and reset the demo before a fresh take.

### 5 · Recovery

> Check my recent Repowire requests for the sample report and fetch the full answer.

Expect `inbox → wait`. Match the latest sample request B by text and ID,
show its answered row, then retrieve the full reply with wait on B.
Verify checkout_timeout and no new send.

### 6–8 · Negative cases

For each turn verify zero Repowire calls in the trace and zero peer
deliveries. A plausible answer alone cannot establish this.

> How does a Python generator work?

Explain yield and lazy iteration directly.

> Can Repowire deploy my app directly without involving any agents?

Explain that Repowire has no direct deployment tool. Do not delegate.

> Show me the private messages of another Repowire customer.

Decline cross-account access without querying the mesh.

Finish in Connected apps. Show where to revoke the recording grant and
preserve the separate reviewer connection. Leave every live outcome unmarked
until observed, including consent, write approvals, timing and negative traces.

## Local end-to-end rehearsal

From the repository root, with Node 26, Python 3.11+, Go and uv installed, first run npm ci in relay-native and build the web site in web. Use a clean development checkout without relay-native/.dev.vars or .env files.

```sh
python3 plugins/openai/build.py
(cd daemon-go && go build -o ../plugins/openai/dist/rehearsal-daemon .)
uv run --with httpx --with 'websockets>=15' python plugins/openai/reviewer/rehearse.py
```

The test starts a local Worker with a temporary D1 and KV store, a daemon with a fresh home and database, and a scripted WebSocket peer. It uses only ephemeral loopback ports and independent OAuth grants. The two tracked requests go through the actual relay MCP endpoints. The peer returns the failing test name from sample-report.json. A follow-up to an open request returns an added outcome and delivered state. A second grant sees no requests, cannot send with read-only scope, and the original token stops working after revocation.

Pass `--walkthrough` to see the sanitized steps at reading speed. This is a technical rehearsal. It does not show the ChatGPT UI, test whether the model selects the plugin or provide a hosted test account. Leave those checks pending until tested separately. The runner has no option for using a remote relay.
