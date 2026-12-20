// Managed: one Durable Object per tenant, the hosted machine of that tenant's
// mesh (rfcs/managed-in-the-mesh.md). The class is thin: its behaviour is
// impl.ts, built as its own module (build-managed.mjs) and loaded on the
// object's first wake, so the Worker's startup, which every daemon dial
// waits for, never compiles it (startup-budget.py). Only the tenant's own
// Tenant object reaches it, by the same name.
import { DurableObject } from "cloudflare:workers";
import type { Env } from "../env";
import type { AgentSpec, Answer, ManagedImpl } from "./impl";
import type { Totals } from "./ledger";

export type { Agent, AgentSpec, Answer, Settled } from "./impl";

// The separately built module. Wrangler leaves the specifier as written and
// the runtime resolves it against the Worker's main module (as src/mcp-server.ts).
const managedModule = { load: () => import("../gen/managed.mjs") };

export class Managed extends DurableObject<Env> {
	private loaded?: Promise<ManagedImpl>;

	// impl is the behaviour, loaded once. A failed load is not kept: the
	// next call imports again, and this one's caller sees the error.
	impl(): Promise<ManagedImpl> {
		this.loaded ??= managedModule.load().then(
			(m) => new m.ManagedImpl(this.ctx, this.env),
			(err) => {
				this.loaded = undefined;
				throw err;
			},
		);
		return this.loaded;
	}

	async createAgent(spec: AgentSpec): ReturnType<ManagedImpl["createAgent"]> {
		return (await this.impl()).createAgent(spec);
	}

	async agents(): ReturnType<ManagedImpl["agents"]> {
		return (await this.impl()).agents();
	}

	async usage(sinceDay: string): Promise<Totals> {
		return (await this.impl()).usage(sinceDay);
	}

	async remote(fromMachine: string, method: string, path: string, body: Uint8Array, deadline: number): Promise<Answer> {
		return (await this.impl()).remote(fromMachine, method, path, body, deadline);
	}
}
