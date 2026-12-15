// A key-registry outage is 503 "key registry unavailable" on every route
// that checks a key, never 401 (a daemon or app must not drop a good key)
// and never a bare 500. The walk takes every route the Worker serves, so a
// route added later is covered without listing it here.
import { env } from "cloudflare:workers";
import { describe, expect, it, vi } from "vitest";
import { apiRoutes } from "../src/api/routes";
import { dashboardRoutes } from "../src/dashboard/routes";
import type { Env } from "../src/env";
import worker from "../src/index";
import { mcpRoutes } from "../src/mcp/routes";
import { oauthRoutes } from "../src/oauth/routes";
import { pushRoutes } from "../src/push/routes";
import type { Route } from "../src/route";
import { tunnelRoutes } from "../src/tunnel/routes";

const E = env as unknown as Env;
const KEY = "rw_" + "k".repeat(40);

// down is the Worker's D1 with relay_keys unreadable: every statement that
// names it fails when run, alone or in a batch. touched says whether the
// request reached it.
function down(): { db: D1Database; touched: () => boolean } {
	let touched = false;
	const sqlOf = new WeakMap<object, string>();
	const fail = async () => {
		touched = true;
		throw new Error("D1_ERROR: the database is unavailable");
	};
	const wrap = (stmt: D1PreparedStatement, sql: string): D1PreparedStatement => {
		const proxy = new Proxy(stmt, {
			get(target, prop) {
				if (prop === "bind") return (...args: unknown[]) => wrap(target.bind(...args), sql);
				if (["first", "all", "run", "raw"].includes(prop as string) && sql.includes("relay_keys")) return fail;
				const v = Reflect.get(target, prop, target);
				return typeof v === "function" ? v.bind(target) : v;
			},
		});
		sqlOf.set(proxy, sql);
		return proxy;
	};
	const db = new Proxy(E.RELAY_DB, {
		get(target, prop) {
			if (prop === "prepare") return (sql: string) => wrap(target.prepare(sql), sql);
			if (prop === "batch")
				return async (stmts: D1PreparedStatement[]) => {
					if (stmts.some((s) => (sqlOf.get(s) ?? "").includes("relay_keys"))) return fail();
					return target.batch(stmts);
				};
			const v = Reflect.get(target, prop, target);
			return typeof v === "function" ? v.bind(target) : v;
		},
	});
	return { db, touched: () => touched };
}

// concrete is a request path a route's pattern matches: each :param and *
// becomes one segment.
function concrete(route: Route): string {
	return route.pattern.pathname.replace(/:[A-Za-z_]+/g, "x").replace(/\*/g, "x");
}

function request(method: string, path: string): Request {
	const url = new URL("https://relay.test" + path);
	if (path === "/ws/relay") url.searchParams.set("daemon_id", "desk");
	const headers: Record<string, string> = { "X-API-Key": KEY, Authorization: `Bearer ${KEY}`, Cookie: `rw_token=${KEY}`, Origin: "https://relay.test" };
	if (path === "/ws/relay") headers.Upgrade = "websocket";
	const body = method === "GET" || method === "HEAD" ? undefined : path === "/mcp" ? '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' : "{}";
	if (body) headers["Content-Type"] = "application/json";
	return new Request(url, { method, headers, body });
}

describe("a key-registry outage", () => {
	it("is 503 key registry unavailable on every route that checks a key", async () => {
		vi.spyOn(console, "error").mockImplementation(() => {});
		const routes = [...tunnelRoutes, ...apiRoutes, ...mcpRoutes, ...oauthRoutes, ...pushRoutes, ...dashboardRoutes];
		const cases = new Map<string, [string, string]>();
		for (const r of routes) for (const m of r.method === "*" ? ["GET", "POST"] : [r.method]) cases.set(`${m} ${concrete(r)}`, [m, concrete(r)]);
		// The fallback tunnel: a client request and a daemon's dial.
		cases.set("GET /peers", ["GET", "/peers"]);
		cases.set("GET /ws/relay", ["GET", "/ws/relay"]);
		const checked: string[] = [];
		const wrong: string[] = [];
		for (const [name, [method, path]] of cases) {
			const { db, touched } = down();
			// MCP checks a relay key only under its loopback test auth.
			const r = await worker.fetch(request(method, path), { ...E, RELAY_DB: db, MCP_TEST_AUTH: "1", OAUTH_ISSUER: "http://127.0.0.1:8792" } as Env);
			if (!touched()) continue;
			checked.push(name);
			const text = await r.text();
			if (r.status !== 503 || text !== '{"detail":"key registry unavailable"}\n') wrong.push(`${name}: ${r.status} ${text.slice(0, 80)}`);
		}
		expect(wrong).toEqual([]);
		// The walk must reach the key routes, or it proves nothing.
		for (const must of ["GET /ws/relay", "GET /peers", "GET /api/v1/daemons", "POST /api/v1/keys/rotate", "GET /api/v1/devices", "POST /api/v1/pair", "POST /push/devices/verify", "POST /mcp"]) {
			expect(checked, must).toContain(must);
		}
	});
});
