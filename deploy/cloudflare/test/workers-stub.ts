// cloudflare:workers for tests in Node: only the Durable Object base class
// the Worker extends. The Relay object itself is not exercised here.
export class DurableObject<Env = unknown> {
	constructor(
		public ctx: unknown,
		public env: Env,
	) {}
}
