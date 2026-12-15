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
	private exited: (() => void) | undefined;
	private exit = Promise.resolve();
	start() {
		this.running = true;
		this.starts++;
		this.perRun.push(0);
		this.exit = new Promise((resolve) => (this.exited = resolve));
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
				return new Response(this.healthy ? "ok" : "no", { status: this.healthy ? 200 : 503 });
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
});
