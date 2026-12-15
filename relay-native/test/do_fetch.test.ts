// No Durable Object is ever fetched with a client's URL. Workers Logs files
// an object's fetch invocation under its request URL, and attaches that URL
// to every console event in it, so a client path there (a share id, a key,
// a peer path) would reach the logs. RPC invocations are filed under their
// method name: the client's request goes to the Tenant only as an RPC
// argument, and the one fetch is the dial, to a URL the Worker builds with
// the daemon's id and install alone. A new stub.fetch with a client URL
// fails here, not silently in the logs.
import { env } from "cloudflare:workers";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import { DIAL_OP } from "../src/tunnel/ops";
import { owner } from "./daemon";

afterEach(() => vi.restoreAllMocks());

const MARK = "mk7secret";

// watched is env with every Durable Object namespace's stubs recording the
// URL of each fetch made on them.
function watched(fetched: string[]): Env {
	const base = env as unknown as Env;
	const stub = (s: object) =>
		new Proxy(s, {
			get(t, p) {
				if (p === "fetch") return (input: Request | string, init?: RequestInit) => {
					fetched.push(new Request(input, init).url);
					return (t as { fetch: typeof fetch }).fetch(input, init);
				};
				// An RPC stub's methods are remote: call through the stub, never bind.
				if (typeof p === "symbol" || p === "then") return Reflect.get(t, p);
				return (...args: unknown[]) => (t as Record<string, (...a: unknown[]) => unknown>)[p](...args);
			},
		});
	const namespace = (n: object) =>
		new Proxy(n, {
			get(t, p) {
				const v = Reflect.get(t, p);
				if (typeof v !== "function") return v;
				if (p === "getByName" || p === "get") return (...args: unknown[]) => stub(v.apply(t, args));
				return v.bind(t);
			},
		});
	return { ...base, TENANT: namespace(base.TENANT), LIMITER: namespace(base.LIMITER), BELL: namespace(base.BELL) } as Env;
}

describe("Durable Object fetches", () => {
	it("are only ever the dial, to the Worker's own URL with the daemon's id and install, whatever the client sent", async () => {
		const o = await owner();
		const fetched: string[] = [];
		const e = watched(fetched);
		const key = { "X-API-Key": o.key };
		const at = (path: string, init: RequestInit = {}) => worker.fetch(new Request("https://relay.test" + path, init), e);
		// No daemon connected yet, so tunnelled requests answer at once.
		await at(`/peers/${MARK}/messages?q=${MARK}`, { headers: key });
		await at(`/events/stream?peer=${MARK}`, { headers: key });
		await at(`/api/v1/machines?x=${MARK}`, { headers: key });
		await at(`/api/v1/devices?x=${MARK}`, { headers: key });
		await at(`/s/sh_${MARK}`);
		await at(`/s/sh_${MARK}/stream`);
		await at(`/s/sh_${MARK}/ask`, { method: "POST", body: "{}" });
		await at(`/api/v1/share/sh_${MARK}`, { method: "DELETE", headers: key });
		await at(`/d/${o.key}/peers/${MARK}`);
		await at(`/peers?api_key=${o.key}&x=${MARK}`);
		// Last: the dial, with extra query and a path-like daemon id.
		const dial = await at(`/ws/relay?daemon_id=desk&install=i1&extra=${MARK}&api_key=${o.key}`, { headers: { ...key, Upgrade: "websocket", Connection: "Upgrade" } });
		expect(dial.status).toBe(101);
		dial.webSocket?.accept();
		dial.webSocket?.close();
		expect(fetched.length).toBeGreaterThan(0); // the control: the dial was seen
		for (const u of fetched) {
			const url = new URL(u);
			expect(url.origin + url.pathname).toBe(DIAL_OP);
			expect([...url.searchParams.keys()].sort()).toEqual(["daemon_id", "install"]);
		}
		expect(fetched.join("\n")).not.toContain(MARK);
		expect(fetched.join("\n")).not.toContain(o.key);
	});
});
