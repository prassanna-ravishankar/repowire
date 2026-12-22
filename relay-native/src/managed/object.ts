// Managed: one Durable Object per tenant, the hosted machine of that tenant's
// mesh (rfcs/managed-in-the-mesh.md). The class is thin: its behaviour is
// impl.ts, built as its own module (build-managed.mjs) and loaded on the
// object's first wake, so the Worker's startup, which every daemon dial
// waits for, never compiles it (startup-budget.py). Only the tenant's own
// Tenant object reaches it, by the same name.
import { DurableObject } from "cloudflare:workers";
import { managedModule } from "../managed-module";
import type { Env } from "../env";
import type { AgentSpec, Answer, ManagedImpl } from "./impl";
import type { BudgetView } from "./impl";
import { pilotOwner } from "./owner";
import type { Totals } from "./ledger";

export type { Agent, AgentSpec, Answer, BudgetView, Settled } from "./impl";

export class Managed extends DurableObject<Env> {
	private loaded?: Promise<ManagedImpl>;

	// impl is the behaviour, loaded once. A failed load is not kept: the
	// next call imports again, and this one's caller sees the error.
	impl(): Promise<ManagedImpl> {
		const pilot = this.env.MANAGED_ENABLED === "owner";
		if (this.env.RELAY_HOLD === "1" || (pilot ? !pilotOwner(this.env.MANAGED_OWNER, this.ctx.id.name) : this.env.MANAGED_ENABLED !== "1")) {
			throw new Error("managed unavailable");
		}
		this.loaded ??= managedModule.load().then(async (m) => {
			const impl = new m.ManagedImpl(this.ctx, this.env);
			if (pilot) {
				const result = await impl.createAgent({ id: "scout", circle: "managed", description: "Single-turn Cloudflare AI assistant. No tools or conversation memory." });
				if (result.status !== 200 && result.status !== 201) throw new Error("managed agent unavailable");
			}
			return impl;
		}).catch((err) => {
			this.loaded = undefined;
			throw err;
		});
		return this.loaded;
	}

	async createAgent(spec: AgentSpec): ReturnType<ManagedImpl["createAgent"]> {
		if (this.env.MANAGED_ENABLED !== "1") return { status: 403 };
		return (await this.impl()).createAgent(spec);
	}

	async agents(): ReturnType<ManagedImpl["agents"]> {
		return (await this.impl()).agents();
	}

	async usage(sinceDay: string): Promise<Totals> {
		return (await this.impl()).usage(sinceDay);
	}

	async budget(): Promise<BudgetView> {
		return (await this.impl()).budgetView();
	}

	async budgetSet(patch: unknown): Promise<ReturnType<ManagedImpl["budgetSet"]>> {
		return (await this.impl()).budgetSet(patch);
	}

	async remote(fromMachine: string, method: string, path: string, body: Uint8Array, deadline: number): Promise<Answer> {
		return (await this.impl()).remote(fromMachine, method, path, body, deadline);
	}
}
