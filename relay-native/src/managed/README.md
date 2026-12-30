# Managed: operation and limits

The relay represents a hosted agent as a machine named `managed`. A separate private Worker runs one Managed Durable Object per enabled account. Only the authenticated relay tenant determines the object name.

## Private pilot

The production relay binds the Managed namespace from `repowire-managed`. That service binds the relay’s Tenant namespace to push settlements. Neither adds a public management route. The service has no routes, workers.dev hostname or preview URLs.

Both Workers require `MANAGED_ENABLED=owner` and the same private `MANAGED_OWNER` secret. Its value is the exact internal tenant ID from the authenticated machines response, never an API key. Both Workers compare the secret to the object name. Missing or unmatched configuration denies access. A daemon already connected as managed keeps its name. The pilot has one agent, `scout@managed`, in the shared circle `managed`. Only the private service binds Workers AI. Other relay tenants keep the existing behavior.

Deploy the private service first using `wrangler.managed.jsonc`, then the relay using the production environment of `wrangler.jsonc`. Keep OAuth and all existing bindings intact. Verify the owner sees Scout, another tenant cannot see it, and all prior machines reconnect. To disable the pilot, unset MANAGED_ENABLED in the relay and redeploy or restore the previous native relay version. Keep the service namespace for recovery. Keep the existing relay route in place. A relay deployment can briefly reconnect WebSockets.

For the isolated client see [pilot instructions](../../pilot/client/README.md). Local fixtures use MANAGED_ENABLED=1 and explicit per-tenant RPCs. These fixture calls cannot enable or provision agents in owner mode. Local tests use a fake provider. Run the paid smoke separately.

## Accounts

`MANAGED_ENABLED=accounts` on both Workers opens the machine to the accounts an admin approved (`src/managed/grant.ts`). The grant is a row of the D1 table `managed_accounts` (the sign-in lane's migration: `github_id`, `login`, `tenant`, `status`, `monthly_cents`) whose `tenant` is the exact internal tenant id and whose `status` is `approved`; `monthly_cents` is the admin's ceiling on that account's spend a month, a whole number of cents, zero admitting nothing. No row, any other status, a missing or malformed amount, a missing table or a failed read all deny; the failure is logged without the tenant. Nothing else grants access, and the fixture RPCs stay fixture-only.

The Tenant reads the row on every gate: the machine's row in the machines list, the reservation of the name `managed` at dial, every request routed to the machine, and the budget RPCs. Nothing holds a grant past the request that read it, so the admin's change is in force for the next request. Each call hands the grant to the Managed object, which in this mode opens only to a call carrying one; the private service needs no database binding. The object provisions `scout@managed` as the pilot does.

Suspending or revoking an account (any status but `approved`) admits no new run and takes the machine out of the tenant's view and routing at once. A run the machine admitted before that finishes inside it and is charged as any run; its settlement push is refused by the Tenant (the account has no machine to push to), and the source reads the answer back once the account is approved again. The name `managed` is any daemon's while the account has no grant, and a daemon connected as it keeps the name when the grant returns, managed staying off until it goes.

The ceiling stands over the owner's own monthly cap: the lower of `monthly_cents` and `ownerUsdPerMonth` is the month's cap at admission, and a refusal names which one bound (`the account's monthly ceiling` or `owner this month`). The budget read carries it apart from the caps as `ceiling_usd_per_month` (`null` in the owner and fixture modes, which have none); the owner's caps are never clamped to it.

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

- Admission (`Ledger.admit`, one synchronous step) weighs the day's and month's charges, the holds of runs in flight and this run's hold against the owner's caps (`budget.ts`; the defaults in `limits.ts` are $2 an owner a day, $20 an owner a month, $1 an agent a day, 4 runs in flight). A cap reached admits nothing. A refusal settles the request with the refusal as `close_reason` and is metered as a `limit` event, not a run.
- The hold is persisted on the run's row. An instance that dies with runs in flight charges each its hold on the next start (`interrupt`, through the same settle path and event id as a normal end), so an interruption never frees a budget that may have been spent, and never charges twice.
- Settle replaces the hold with the charge: the provider's reported usage, basis `reported`, an answer without text included; or, when the provider confirmed nothing (timeout, error, unreadable answer, answer without usage, interruption), the hold itself, basis `estimated`. `usage()` totals carry both: `cost_usd` is everything charged against the budgets, `estimated_usd` the part no provider confirmed.

Every admitted run is charged exactly once, keyed by `(agent, request id)`; a retried request reads the recorded result and runs nothing.

## Caps the owner sets

In the pilot, open **Machines → managed → Spending limits** on the relay dashboard. The owner can see model spend, reserved amounts and remaining budgets, then edit limits without making an inference call. Blank agent overrides inherit the daily default. Zero blocks new runs for that scope. Closing and reopening refreshes the snapshot. Usage includes estimates when the provider did not report a cost. Hosting fees are separate.

The private dashboard handler at `/dashboard/managed-budget` requires the pilot owner cookie. A paired device key cannot use it. GET calls `Tenant.managedBudget()`. Same-origin JSON PATCH calls `Tenant.managedBudgetSet(patch)`. The Managed object persists settings in `budget` and individual daily overrides in `budget_agent`. Missing settings use defaults. Deploy the private service before the relay and dashboard.

- A patch names the caps it changes (`ownerUsdPerDay`, `ownerUsdPerMonth`, `agentUsdPerDay`, `runUsdMax`, `runsInFlight`): a number sets one, `null` returns it to the default, a cap left out keeps its value. `agents` does the same per agent id (`{ scout: 0.25, helper: null }`): an agent's own daily amount, `null` returning it to `agentUsdPerDay`; an id that is not one of the tenant's agents is refused. Daily and monthly amounts are dollars to the cent from $0 to $10,000; `runUsdMax` to the hundredth of a cent from $0 to $100 (a run's worst case is a fraction of a cent, so $0.008 is a meaningful setting); runs in flight a whole number from 0 to 32. Anything else, an unknown key included, is refused 400 with the reason and changes nothing; nothing is clamped or rounded, so the caps in force are always exactly what the owner set.
- `runUsdMax` (default $0.01) is weighed against the run's hold, its worst case, before anything else and before any provider call: a hold over it refuses `run_cap`. It is the owner's cap; the platform's own bound (`provider_runtime.ts` `BOUNDS.maxRunUsd`) is separate and refuses `run_cost_cap` first, so no owner setting can take a run past it.
- Zero admits nothing new: every cap is checked as reached-or-over before the hold is added.
- An edit applies to the next admission. It is one synchronous step against admissions, so a burst is weighed either wholly against the old caps or wholly against the new. A run already admitted keeps its hold, keeps running and is charged what it used: an edit never ends a run and never bills one again. The ledger is untouched by edits, so what was spent today counts against a cap set later.
- The read (`BudgetView`) carries the caps (`agents` holding only the per-agent amounts set), the defaults, when they were last set, and what stands against them now for the owner and for each agent: the day's charges (with the estimated part), the month's, the holds of runs in flight and their count, with the daily cap in force for that agent and whether it is the agent's own. The same numbers admission weighs.

## Admission rate

Before any row is written, a new request spends a token from two buckets in the object's own storage (`rate.ts`, limits in `RATE`), in the same synchronous step that records it:

| Bucket | Burst | Sustained | Guards |
| --- | --- | --- | --- |
| source | 10 | 10 a minute | new asks and notifies from one source peer (machine and peer id) |
| owner | 30 | 30 a minute | new asks and notifies for the tenant, all sources together |
| fences | 20 | 20 a minute | fences one source leaves by reading ids that never arrived |

The source's bucket is spent before the tenant's, so one source exhausts its own before it can drain the shared one. A refusal is `429 {error: "rate_limited", retry_after_s}`: nothing was recorded and nothing ran (the daemon's source side treats a 429 at admission as definite and worth a retry). A retry of a recorded id reads its record and spends nothing, so idempotent retries are never rate limited. The buckets are rows, so a cold start keeps the count.

## Retention

Cross-machine records live for the daemon's fixed window, 7 days from the id's time (`retention.ts`, `REMOTE_WINDOW_S`), longer than the 6-day create horizon, so a resend or read-back of an id finds its record for as long as one may come. A read of an id past the window answers `410 expired`; a create of one is refused as stale before any lookup.

The sweep is lazy: a request runs it when one is due, at most once an hour, in bounded batches (20 statements of 500 rows), so no request waits long and a backlog is taken in parts. Past the window it deletes settled records, fences, ended runs (by start time, with their record) and the usage events that deduplicated their charges. It never touches a run still working or a record not yet settled; on a cold start, recovery ends those before the first sweep. Daily usage rollups (the budgets' history), the agents and the store epoch stay. A notify's record settles when its run ends, so it is terminal by the time the window passes.

## Checks

```sh
cd relay-native
npx tsc && npx tsc -p test
npx vitest run test/managed-rules.test.ts test/managed.test.ts test/managed-provider.test.ts test/managed-admission.test.ts
python3 startup-budget.py
```

The opt-in smoke makes one real call to Workers AI, billed to the wrangler login of the machine running it, at most the printed hold:

```sh
MANAGED_SMOKE=1 npx vitest run --config vitest.smoke.config.mts
```
