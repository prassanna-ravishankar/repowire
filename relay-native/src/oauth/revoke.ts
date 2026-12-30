// revokeTenantGrants is relayserver revokeGrants, for a key rotation that
// does not keep shares: every grant the account approved up to now ends. The
// watermark in D1 is what /mcp checks, so it holds in every colo at once; the
// library's store is then cleared of them (in the MCP module), and the count
// is the rotation's grants_revoked. In the main module: rotation must not
// load the MCP module just to refuse, only to count.
import type { Env } from "../env";
import { loadMcpModule } from "../mcp-server";

export async function revokeTenantGrants(env: Env, tenant: string): Promise<number> {
	await env.RELAY_DB.prepare("INSERT INTO oauth_tenant_revoked(tenant,at) VALUES(?,?) ON CONFLICT(tenant) DO UPDATE SET at=excluded.at").bind(tenant, Date.now()).run();
	if (!env.OAUTH_ISSUER || !env.OAUTH_KEY) return 0; // no OAuth here, so no grants
	const module = await loadMcpModule();
	if (!module) throw new Error("the OAuth module did not load; the grants are refused, but not cleared");
	return module.revokeAllGrants(env, env.OAUTH_ISSUER, tenant);
}
