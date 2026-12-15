import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Relay } from "../src/index";

// A container that behaves like Cloudflare's: signal(SIGTERM) makes the relay
// exit a little later (its drain and Litestream's final sync), monitor()
// resolves when it has, and /health answers as told.
class FakeContainer {
	running = false;
	signals = 0;
	perRun: number[] = [0]; // SIGTERMs each started container got (index 0: one already running)
	starts = 0;
	healthy = true;
	probes = 0; // the object's own /health checks (a string URL), not forwarded requests
	images = { relay: "relay-image" };
	failStarts = 0; // the next this many starts exit before they are ready (a failed restore)
	failing = false;
	launches: Record<string, string>[] = []; // the env each start got
	private exited: (() => void) | undefined;
	private exit = Promise.resolve();
	start(options?: { env?: Record<string, string> }) {
		this.running = true;
		this.starts++;
		this.perRun.push(0);
		this.launches.push(options?.env ?? {});
		this.exit = new Promise((resolve) => (this.exited = resolve));
		this.failing = this.failStarts > 0;
		if (this.failing) {
			this.failStarts--;
			setTimeout(() => {
				this.running = false;
				this.exited?.();
			}, 5);
		}
	}
	signal() {
		this.signals++;
		this.perRun[this.perRun.length - 1]++;
		setTimeout(() => {
			this.running = false;
			this.exited?.();
		}, 20);
	}
	monitor() {
		return this.exit;
	}
	async destroy() {
		this.running = false;
		this.exited?.();
	}
	async setInactivityTimeout() {}
	getTcpPort() {
		return {
			fetch: async (input: string | Request) => {
				if (typeof input === "string") this.probes++;
				const ok = this.healthy && !this.failing;
				return new Response(ok ? "ok" : "no", { status: ok ? 200 : 503 });
			},
		};
	}
}

function relay(container: FakeContainer, env: Record<string, string> = {}) {
	const storage = new Map<string, unknown>();
	const ctx = {
		container,
		storage: { get: async (k: string) => storage.get(k), put: async (k: string, v: unknown) => void storage.set(k, v) },
		blockConcurrencyWhile: async (f: () => Promise<void>) => f(),
		waitUntil: () => undefined,
	};
	const e = { REPLICA_URL: "file:///r", OAUTH_ISSUER: "https://x", RESTART_GENERATION: "1", EDGE_SECRET: "s".repeat(32), ...env };
	return { object: new Relay(ctx as never, e as never), env: e };
}

const request = () => new Request("https://relay.test/health");

beforeEach(() => {
	vi.stubGlobal("scheduler", { wait: (ms: number) => new Promise((r) => setTimeout(r, Math.min(ms, 1))) });
	vi.spyOn(console, "log").mockImplementation(() => undefined);
	vi.spyOn(console, "error").mockImplementation(() => undefined);
});
afterEach(() => {
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

describe("the relay's lifecycle", () => {
	it("drains a running relay once, however many held requests arrive", async () => {
		const container = new FakeContainer();
		container.running = true;
		const { object } = relay(container, { RELAY_HOLD: "1" });
		const answers = await Promise.all(Array.from({ length: 10 }, () => object.fetch(request())));
		expect(answers.map((a) => a.status)).toEqual(Array(10).fill(503));
		expect(container.signals).toBe(1);
		expect(container.running).toBe(false);
		// Held and stopped: later requests signal nothing.
		await object.fetch(request());
		expect(container.signals).toBe(1);
	});

	it("drains once when a launch change and many requests race, then starts one relay", async () => {
		const container = new FakeContainer();
		container.running = true; // launched by an earlier deploy: its fingerprint is not this one's
		const { object } = relay(container);
		const answers = await Promise.all(Array.from({ length: 10 }, () => object.fetch(request())));
		expect(answers.every((a) => a.status === 200)).toBe(true);
		expect([container.signals, container.starts]).toEqual([1, 1]);
	});

	it("checks a running relay once for requests that arrive together, not once each", async () => {
		const container = new FakeContainer();
		const { object } = relay(container);
		await object.fetch(request());
		const before = container.probes;
		await Promise.all(Array.from({ length: 10 }, () => object.fetch(request())));
		expect(container.probes - before).toBe(1);
	});

	it("signals a wedged relay once when a hold lands during its drain", async () => {
		const container = new FakeContainer();
		const { object, env } = relay(container);
		await object.fetch(request()); // starts the relay (this object's own launch)
		container.healthy = false; // wedged from now on
		const running = object.fetch(request()).catch(() => undefined);
		await new Promise((r) => setTimeout(r, 50)); // past the wedge threshold: its drain is under way
		env.RELAY_HOLD = "1";
		const held = await Promise.all(Array.from({ length: 5 }, () => object.fetch(request())));
		await running;
		expect(held.map((a) => a.status)).toEqual(Array(5).fill(503));
		// The wedge's drain and the hold never overlap: no container got a second SIGTERM.
		expect(Math.max(...container.perRun)).toBe(1);
		expect(container.running).toBe(false);
	});

	it("holds, starting nothing, while REPLICA_URL still holds the placeholder, and never logs its value", async () => {
		const container = new FakeContainer();
		const { object } = relay(container, { REPLICA_URL: "s3://repowire-relay/relay?endpoint=ACCOUNT_ID.r2.cloudflarestorage.com" });
		const answers = await Promise.all(Array.from({ length: 3 }, () => object.fetch(request())));
		expect(answers.map((a) => a.status)).toEqual([503, 503, 503]);
		expect(answers[0].headers.get("Retry-After")).toBe("30");
		expect(container.starts).toBe(0);
		const errors = vi.mocked(console.error).mock.calls.map((c) => String(c[0]));
		expect(errors).toEqual(["relay held: REPLICA_URL still holds the ACCOUNT_ID placeholder; deploy with --var REPLICA_URL:<the replica>"]);
		expect(errors.join()).not.toContain("s3://");
	});

	it("starts a relay whose start failed again after a doubling backoff, answering 503 meanwhile", async () => {
		let now = 1_000_000;
		vi.spyOn(Date, "now").mockImplementation(() => now);
		const container = new FakeContainer();
		container.failStarts = 2; // e.g. REQUIRE_REPLICA and an R2 blip at a routine restart
		const { object } = relay(container, { REQUIRE_REPLICA: "1" });

		const first = await object.fetch(request());
		expect([first.status, first.headers.get("Retry-After"), container.starts]).toEqual([503, "5", 1]);
		// Inside the backoff: nothing is started.
		const waiting = await Promise.all(Array.from({ length: 5 }, () => object.fetch(request())));
		expect(waiting.map((a) => a.status)).toEqual(Array(5).fill(503));
		expect(container.starts).toBe(1);

		now += 5_000;
		const second = await object.fetch(request());
		expect([second.status, second.headers.get("Retry-After"), container.starts]).toEqual([503, "10", 2]);

		now += 10_000;
		const third = await object.fetch(request());
		expect([third.status, container.starts]).toEqual([200, 3]);
		expect(container.launches.every((env) => env.REQUIRE_REPLICA === "1")).toBe(true);

		const lines = [...vi.mocked(console.error).mock.calls, ...vi.mocked(console.log).mock.calls].map((c) => String(c[0])).filter((l) => l.startsWith("relay start"));
		expect(lines).toEqual([
			"relay start failed: the relay exited before it was ready (REQUIRE_REPLICA is set: a replica that cannot be restored stops it); start attempt 1, next in 5 s",
			"relay start failed: the relay exited before it was ready (REQUIRE_REPLICA is set: a replica that cannot be restored stops it); start attempt 2, next in 10 s",
			"relay started after 2 failed start attempts",
		]);
		expect(lines.join()).not.toContain("file://");

		// A later failure starts the backoff over: the count was reset.
		container.running = false;
		container.failStarts = 1;
		const again = await object.fetch(request());
		expect(again.headers.get("Retry-After")).toBe("5");
	});

	it("caps the backoff at five minutes", async () => {
		let now = 0;
		vi.spyOn(Date, "now").mockImplementation(() => now);
		const container = new FakeContainer();
		container.failStarts = 10;
		const { object } = relay(container);
		const waits: string[] = [];
		for (let i = 0; i < 8; i++) {
			const answer = await object.fetch(request());
			waits.push(answer.headers.get("Retry-After") ?? "");
			now += 10 * 60_000;
		}
		expect(waits).toEqual(["5", "10", "20", "40", "80", "160", "300", "300"]);
	});

	it("passes REQUIRE_REPLICA to the relay only when it is set, so the shadow's launch is unchanged", async () => {
		const shadow = new FakeContainer();
		await relay(shadow).object.fetch(request());
		expect("REQUIRE_REPLICA" in shadow.launches[0]).toBe(false);
		const production = new FakeContainer();
		await relay(production, { REQUIRE_REPLICA: "1" }).object.fetch(request());
		expect(production.launches[0].REQUIRE_REPLICA).toBe("1");
	});
});
