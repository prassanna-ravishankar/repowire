# Managed: operation and limits

The managed machine is a tenant's hosted agent runtime inside the relay Worker: one `Managed` Durable Object per tenant, reached by the tenant's `Tenant` object over in-process RPC as the reserved machine `managed`. This file says how to turn it on, what it runs on, what bounds every run, and what the ledger records. The design is in the vault note `investigations/repowire-managed/native-slice-2026-12.md`.

## Off by default

Three settings, all unset in every environment in `wrangler.jsonc`:

| Setting | Where | Meaning |
| --- | --- | --- |
| `MANAGED_ENABLED=1` | var | A tenant may have managed on. Unset: `managed` is an absent machine, any daemon may use the name. |
| per-tenant switch | `Tenant.managedSet(true)`, RPC only | This tenant's managed machine is on. No HTTP route sets it. |
| `MANAGED_PROVIDER=workers-ai` with an `AI` binding (`"ai": {"binding": "AI"}`) | var and binding | Runs go to Workers AI. Unset: every run settles `no_provider: managed has no inference provider configured`, charging nothing. |

`MANAGED_MODEL` names a Workers AI model priced in `provider.ts` (`WORKERS_AI_MODELS`); unset, `@cf/zai-org/glm-4.7-flash`. A model without a price entry fails at startup, loudly. Echo (`echoRuntime`) is test-only: tests install it; no configuration selects it.

Workers AI has no local simulation. An `AI` binding in `wrangler.jsonc` makes `wrangler dev`, the conformance run and CI call Cloudflare inference and pay for it, so the binding lives only in `wrangler.smoke.jsonc` for the opt-in smoke below.

## A run

One request from a peer (`/remote/ask` or `/remote/notify` at machine `managed`) is one run of the target agent: one model call, single turn, no tools, no memory. The call carries a fixed system text (`SYSTEM` in `provider_runtime.ts`) and the peer's message framed as `<peer-message>`, as the daemon's hooks frame it. The answer is the ask's reply.

Bounds, in `BOUNDS`, checked before the call so nothing over them is sent:

| Bound | Value | Over it |
| --- | --- | --- |
| input | 32,000 characters, system text included | `input_too_long`, not admitted, nothing held |
| output | 1,024 tokens (`max_completion_tokens`) | the provider cuts the answer |
| cost | $0.01 a run at list price | `run_cost_cap`, the model cannot run at all |
| time | 30 s | `timeout`, run ends unanswered |
| reply | 16,000 characters kept | truncated |

The call is made once. A timeout, a transport error, an unreadable answer or one without visible text (`no_text: finish <reason>`) ends the run unanswered with the reason; nothing is retried, so no run costs two calls. The provider's own words reach neither the peer nor the log: a thrown error logs its class, an answer without text logs its shape (field names and types, finish reason, token counts), never content.

GLM 4.7 reasons by default. The first smoke (2026-12-20) came back with usage and no text; a reasoning pass spending the whole output cap would explain it, though the answer's shape was not kept, so that is the likely cause rather than a confirmed one. The model's entry in `WORKERS_AI_MODELS` sends `chat_template_kwargs.enable_thinking=false`, the switch its binding type documents; the second smoke, with it, passed. Text-less answers now log their shape, so a recurrence would be diagnosable.

## Holds and charges

A run's hold is the most its one call can cost: the model's whole context window of input plus the whole output cap, at list price (for glm-4.7-flash, about $0.0083). No count of our own stands in for the provider's tokenizer, reasoning tokens or chat overhead.

- Admission (`Ledger.admit`, one synchronous step) weighs the day's and month's charges, the holds of runs in flight and this run's hold against the caps in `limits.ts`: $2 an owner a day, $20 an owner a month, $1 an agent a day, 4 runs in flight. A cap reached admits nothing. A refusal settles the request with the refusal as `close_reason` and is metered as a `limit` event, not a run.
- The hold is persisted on the run's row. An instance that dies with runs in flight charges each its hold on the next start (`interrupt`, through the same settle path and event id as a normal end), so an interruption never frees a budget that may have been spent, and never charges twice.
- Settle replaces the hold with the charge: the provider's reported usage, basis `reported`, an answer without text included; or, when the provider confirmed nothing (timeout, error, unreadable answer, answer without usage, interruption), the hold itself, basis `estimated`. `usage()` totals carry both: `cost_usd` is everything charged against the budgets, `estimated_usd` the part no provider confirmed.

Every admitted run is charged exactly once, keyed by `(agent, request id)`; a retried request reads the recorded result and runs nothing.

## Checks

```sh
cd relay-native
npx tsc && npx tsc -p test
npx vitest run test/managed-rules.test.ts test/managed.test.ts test/managed-provider.test.ts
python3 startup-budget.py
```

The opt-in smoke makes one real call to Workers AI, billed to the wrangler login of the machine running it, at most the printed hold:

```sh
MANAGED_SMOKE=1 npx vitest run --config vitest.smoke.config.mts
```
