// Limiter: exact abuse limits, one Durable Object per client network plus
// one per limit for its relay-wide ceiling (relay-native plan, "Limits").
// The Workers Rate Limiting binding counts per location and approximately;
// these are token buckets in the object's storage, refilled lazily when the
// next request reads them. Each bucket is forgotten once it is full again,
// and the object with its last one, so objects do not pile up per address.
import { DurableObject } from "cloudflare:workers";
import { Alarms } from "./alarms";
import { clientNetwork } from "./keys";
import type { Env } from "./env";

// A bucket: burst tokens, one more every everyMs.
interface Bucket {
	everyMs: number;
	burst: number;
}

// A limit (relayserver clientLimit): a per-client bucket checked before a
// relay-wide one, so one noisy address cannot spend every slot.
export interface Limit {
	name: string;
	client: Bucket;
	global?: Bucket;
}

// New relay_keys rows (newKeyRecordLimit): 3 per client, one more a minute;
// 20 at once over all clients, one a second after.
export const NEW_KEYS: Limit = { name: "keys", client: { everyMs: 60_000, burst: 3 }, global: { everyMs: 1_000, burst: 20 } };
// Pairing codes per tenant (native only: Go has no limit on POST
// /api/v1/pair): 10, then one every 6 s. Each code is a row and a bell.
export const PAIR_CODES: Limit = { name: "codes", client: { everyMs: 6_000, burst: 10 } };
// Pairing claims (newPairings): 10 per client, one more every 6 s; 50 at
// once over all clients, 5 a second after.
export const PAIR_CLAIMS: Limit = { name: "claims", client: { everyMs: 6_000, burst: 10 }, global: { everyMs: 200, burst: 50 } };

// A bucket's state: its tokens at `at`, and when it is full again.
interface State {
	tokens: number;
	at: number;
	fullAt: number;
}

// IDLE is the alarm kind that forgets a full bucket (key: its name).
const IDLE = "idle";

export class Limiter extends DurableObject<Env> {
	private readonly alarms = new Alarms(this.ctx);

	// take spends one token of the named bucket, if it has one.
	async take(name: string, bucket: Bucket): Promise<boolean> {
		const now = Date.now();
		const kv = this.ctx.storage.kv;
		const last = kv.get<State>(name);
		const tokens = last ? Math.min(bucket.burst, last.tokens + (now - last.at) / bucket.everyMs) : bucket.burst;
		if (tokens < 1) return false;
		await this.save(name, bucket, tokens - 1, now);
		return true;
	}

	// refund gives back a token take spent, when the ceiling refused.
	async refund(name: string, bucket: Bucket): Promise<void> {
		const last = this.ctx.storage.kv.get<State>(name);
		if (last) await this.save(name, bucket, Math.min(bucket.burst, last.tokens + 1), last.at);
	}

	// save stores a bucket and arms its cleanup for when it is full again.
	private async save(name: string, bucket: Bucket, tokens: number, at: number): Promise<void> {
		const fullAt = at + Math.ceil((bucket.burst - tokens) * bucket.everyMs);
		this.ctx.storage.kv.put(name, { tokens, at, fullAt });
		await this.alarms.arm(IDLE, name, fullAt);
	}

	// idle forgets a bucket that is full again (a full bucket is the same as
	// none), or moves its cleanup to when it will be: arm only moves a
	// deadline earlier, so a later one is a cancel and a fresh arm.
	private async idle(name: string): Promise<void> {
		const state = this.ctx.storage.kv.get<State>(name);
		if (!state || state.fullAt <= Date.now()) {
			this.ctx.storage.kv.delete(name);
			return;
		}
		await this.alarms.cancel(IDLE, name);
		await this.alarms.arm(IDLE, name, state.fullAt);
	}

	// alarm runs the due cleanups; an object left with nothing is deleted,
	// so a client that never returns leaves nothing behind. This is cleanup
	// only; no limit waits on it.
	async alarm(): Promise<void> {
		await this.alarms.run({ [IDLE]: (name) => this.idle(name) });
		if (this.alarms.pending().length === 0 && [...this.ctx.storage.kv.list()].length === 0) {
			await this.alarms.deleteAll();
		}
	}
}

// allow spends one of limit's tokens for the request's client network.
export function allow(env: Env, request: Request, limit: Limit): Promise<boolean> {
	return allowFor(env, `client:${clientNetwork(request)}`, limit);
}

// allowFor spends one of limit's tokens from the bucket named by who (a
// client network, or a tenant), then the relay-wide one if the limit has
// it. A caller refused by the ceiling keeps its token.
export async function allowFor(env: Env, who: string, limit: Limit): Promise<boolean> {
	const own = env.LIMITER.getByName(who);
	if (!(await own.take(limit.name, limit.client))) return false;
	if (!limit.global || (await env.LIMITER.getByName(`global:${limit.name}`).take(limit.name, limit.global))) return true;
	await own.refund(limit.name, limit.client);
	return false;
}
