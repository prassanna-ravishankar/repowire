// The Worker's bindings, shared by every lane. Owned by the integrator. A lane
// adds its bindings in its own block below (or extends Env with its own
// interface, as lane D does), never in another's, so two lanes' PRs never
// touch the same lines.
import type { Bell } from "./api/bell";
import type { Limiter } from "./limiter";
import type { Managed } from "./managed/object";
import type { PushEnv } from "./push/env";
import type { Tenant } from "./tenant";

export interface Env extends PushEnv {
	// ---- shared (integrator) ----
	TENANT: DurableObjectNamespace<Tenant>;
	RELAY_DB: D1Database;
	RELAY_HOLD?: string; // "1": answer 503 to everything, write nothing (rollback)
	CF_VERSION_METADATA?: WorkerVersionMetadata; // which deploy answered, in each request-log line

	// ---- lane A (tunnel, machines) ----

	// ---- lane B (keys, pairing, shares) ----
	LIMITER: DurableObjectNamespace<Limiter>; // exact abuse limits
	BELL: DurableObjectNamespace<Bell>; // pairing long-poll wake-ups

	// ---- lane C (OAuth) ----
	OPENAI_APPS_CHALLENGE?: string; // Public domain proof, only set on the verified host.
	OAUTH_ISSUER?: string; // this relay's public origin, as the Go relay's REPOWIRE_RELAY_OAUTH_ISSUER
	MCP_TEST_AUTH?: string; // "1": a relay key is an MCP bearer (dev and CI only; src/mcp/auth.ts fails closed)
	OAUTH_KEY?: string; // secret: signs consent requests and keys grant user ids (src/oauth/server.ts hmac)
	OAUTH_KV: KVNamespace; // workers-oauth-provider's store: clients, grants, tokens (src/oauth/server.ts)

	// ---- lane D (push): PushEnv, in src/push/env.ts ----

	// ---- lane F (dashboard) ----
	ASSETS: Fetcher; // the dashboard build (web/out)

	// ---- managed (src/managed): the hosted machine, off unless both are set ----
	MANAGED?: DurableObjectNamespace<Managed>; // one per tenant, by the tenant's name; cross-Worker in production
	MANAGED_ENABLED?: string; // "owner": private pilot. "1": local test fixtures only.
	MANAGED_ORIGIN?: string;
	MANAGED_ENROLLMENT?: string; // "public" accepts requests while compute remains in owner mode.
	GITHUB_CLIENT_ID?: string;
	GITHUB_CLIENT_SECRET?: string;
	MANAGED_OWNER?: string; // exact internal tenant name, a Worker secret
	MANAGED_PROVIDER?: string; // "workers-ai": runs go to the AI binding; unset: every run is refused (no_provider)
	MANAGED_MODEL?: string; // a Workers AI model id priced in src/managed/provider.ts; unset: its default
	AI?: unknown; // the Workers AI binding ("ai": {"binding": "AI"}); only on the separate Managed service, see src/managed/README.md
}
