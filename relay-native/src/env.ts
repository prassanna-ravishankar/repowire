// The Worker's bindings, shared by every lane. Owned by the integrator: a
// lane adding a binding adds its line here in its own PR.
import type { PushEnv } from "./push/env";
import type { Tenant } from "./tenant";

export interface Env extends PushEnv {
	TENANT: DurableObjectNamespace<Tenant>;
	RELAY_DB: D1Database;
	ASSETS: Fetcher; // lane F: the dashboard build (web/out)
	RELAY_HOLD?: string; // "1": answer 503 to everything, write nothing (rollback)
}
