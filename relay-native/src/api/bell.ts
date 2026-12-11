// Bell: the wake-up for a pairing's long-polls, one Durable Object per
// pairing. D1 holds the pairing; the bell only counts its changes. A waiter
// reads the count, then the pairing, then waits for the count to move: a
// change committed between the two reads has already rung, so it is never
// missed (Go's waitPairing registers its waiter, then reads again). Nothing
// polls: a wait ends when the pairing changes or its own deadline passes.
import { DurableObject } from "cloudflare:workers";
import type { Env } from "../env";

export class Bell extends DurableObject<Env> {
	// In memory only: a waiting request keeps the object awake, and an
	// object that was evicted has no waiters, so a fresh count of 0 only
	// makes a stale waiter read again.
	private rings = 0;
	private waiters = new Set<() => void>();

	count(): number {
		return this.rings;
	}

	ring(): void {
		this.rings++;
		for (const wake of this.waiters) wake();
		this.waiters.clear();
	}

	// wait returns once the count is not seen, or after ms.
	async wait(seen: number, ms: number): Promise<void> {
		if (this.rings !== seen || ms <= 0) return;
		let wake!: () => void;
		const rung = new Promise<void>((resolve) => {
			wake = resolve;
		});
		this.waiters.add(wake);
		await Promise.race([rung, scheduler.wait(ms)]);
		this.waiters.delete(wake);
	}
}
