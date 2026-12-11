// Lane F: dashboard sign-in and its static files, through the Worker's front
// door. The assets binding serves ../web/out, so build the dashboard first.
import { env, exports } from "cloudflare:workers";
import { describe, expect, it, vi } from "vitest";

const BASE = "https://relay.test";

function newKey(): string {
	return "rw_test_" + crypto.randomUUID().replaceAll("-", "");
}

function get(path: string, init: RequestInit = {}): Promise<Response> {
	return exports.default.fetch(BASE + path, { redirect: "manual", ...init });
}

function signIn(body: string, query = ""): Promise<Response> {
	return get("/auth" + query, { method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" }, body });
}

function withCookie(key: string): RequestInit {
	return { headers: { Cookie: `other=1; rw_token=${key}` } };
}

// connect dials a daemon for key, so sign-in finds one.
async function connect(key: string): Promise<WebSocket> {
	const response = await get("/ws/relay?daemon_id=desk", { headers: { Upgrade: "websocket", Authorization: `Bearer ${key}` } });
	expect(response.status).toBe(101);
	const ws = response.webSocket!;
	ws.accept();
	return ws;
}

describe("landing page", () => {
	it("serves the sign-in page with Go's error message", async () => {
		const r = await get("/?error=no_daemon");
		expect(r.status).toBe(200);
		expect(r.headers.get("Content-Type")).toBe("text/html; charset=utf-8");
		const html = await r.text();
		expect(html).toContain('<p class="error">No daemon is connected for that relay key.</p>');
		expect(html).not.toContain("{{ERROR}}");
	});

	it("shows no error for an unknown code", async () => {
		expect(await (await get("/?error=<script>")).text()).not.toContain('class="error"');
	});

	it("still shows sign-in to a browser with an invalid cookie", async () => {
		const r = await get("/", withCookie("bad"));
		expect(r.status).toBe(200);
		expect(await r.text()).toContain('name="token"');
	});

	it("answers anything but GET with Go's 404, HEAD included", async () => {
		for (const method of ["POST", "HEAD", "PUT"]) {
			const r = await get("/", { method });
			expect(r.status).toBe(404);
			expect(r.headers.get("Content-Type")).toBe("text/plain; charset=utf-8");
		}
	});

	it("sends a signed-in browser to the dashboard", async () => {
		const r = await get("/", withCookie(newKey()));
		expect(r.status).toBe(302);
		expect(r.headers.get("Location")).toBe("/dashboard");
	});
});

describe("sign-in", () => {
	it("refuses a missing key", async () => {
		const r = await signIn("token=%20");
		expect(r.status).toBe(303);
		expect(r.headers.get("Location")).toBe("/?error=missing_token");
	});

	it("refuses a malformed key, and one that is no cookie value", async () => {
		for (const token of ["nope", "rw_abc;Domain=evil.example"]) {
			const r = await signIn("token=" + encodeURIComponent(token));
			expect(r.headers.get("Location")).toBe("/?error=invalid_key");
			expect(r.headers.get("Set-Cookie")).toBeNull();
		}
	});

	it("refuses a key with no daemon connected", async () => {
		const r = await signIn("token=" + newKey());
		expect(r.headers.get("Location")).toBe("/?error=no_daemon");
	});

	it("sets the cookie once a daemon is connected", async () => {
		const key = newKey();
		const ws = await connect(key);
		const r = await signIn("token=" + key);
		expect(r.status).toBe(303);
		expect(r.headers.get("Location")).toBe("/dashboard");
		expect(r.headers.get("Set-Cookie")).toBe(`rw_token=${key}; Path=/; Max-Age=2592000; HttpOnly; Secure; SameSite=Lax`);
		ws.close();
	});

	it("refuses a cross-site form, keeping the cookie for this relay's own page", async () => {
		const key = newKey();
		const ws = await connect(key);
		const foreign = await get("/auth", { method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded", Origin: "https://evil.example" }, body: "token=" + key });
		expect(foreign.status).toBe(303);
		expect(foreign.headers.get("Location")).toBe("/?error=bad_origin");
		expect(foreign.headers.get("Set-Cookie")).toBeNull();
		const foreignRef = await get("/auth", { method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded", Referer: "https://evil.example/phish" }, body: "token=" + key });
		expect(foreignRef.headers.get("Location")).toBe("/?error=bad_origin");
		expect(foreignRef.headers.get("Set-Cookie")).toBeNull();
		const own = await get("/auth", { method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded", Origin: BASE }, body: "token=" + key });
		expect(own.status).toBe(303);
		expect(own.headers.get("Location")).toBe("/dashboard");
		expect(own.headers.get("Set-Cookie")).toBe(`rw_token=${key}; Path=/; Max-Age=2592000; HttpOnly; Secure; SameSite=Lax`);
		ws.close();
	});

	it("reads the key from the query when the body has none, as ParseForm does", async () => {
		const r = await signIn("", "?token=" + newKey());
		expect(r.headers.get("Location")).toBe("/?error=no_daemon");
	});

	it("treats a body over ParseForm's 10 MB cap as no key", async () => {
		const r = await signIn("token=" + newKey() + "&pad=" + "x".repeat(10 << 20));
		expect(r.headers.get("Location")).toBe("/?error=missing_token");
	});

	it("answers 503 when the tenant fails mid-call, rather than claim no daemon", async () => {
		const spy = vi.spyOn(env.TENANT, "getByName").mockReturnValue({
			daemons: () => Promise.reject(new Error("reset")),
		} as unknown as ReturnType<typeof env.TENANT.getByName>);
		try {
			const r = await signIn("token=" + newKey());
			expect(r.status).toBe(503);
			expect(await r.json()).toEqual({ detail: "Could not reach this key's daemons; try again" });
		} finally {
			spy.mockRestore();
		}
	});

	it("reads a form whose content type is upper case, as ParseForm does", async () => {
		const r = await get("/auth", { method: "POST", headers: { "Content-Type": "Application/X-WWW-Form-URLEncoded" }, body: "token=" + newKey() });
		expect(r.headers.get("Location")).toBe("/?error=no_daemon");
	});

	it("answers other methods 405, as Go's ServeMux does", async () => {
		for (const [method, path, allow] of [
			["GET", "/auth", "POST"],
			["POST", "/auth/check", "GET, HEAD"],
			["POST", "/dashboard", "GET, HEAD"],
			["DELETE", "/favicon.ico", "GET, HEAD"],
		]) {
			const r = await get(path, { method });
			expect(r.status, `${method} ${path}`).toBe(405);
			expect(r.headers.get("Allow")).toBe(allow);
		}
	});
});

describe("auth/check", () => {
	it("is 204 with a valid cookie and 401 without, never cached", async () => {
		const ok = await get("/auth/check", withCookie(newKey()));
		expect(ok.status).toBe(204);
		expect(ok.headers.get("Cache-Control")).toBe("no-store");
		expect((await get("/auth/check")).status).toBe(401);
	});

	it("reads only the cookie, never a header key", async () => {
		expect((await get("/auth/check", { headers: { Authorization: `Bearer ${newKey()}` } })).status).toBe(401);
	});
});

describe("dashboard and assets", () => {
	it("redirects to sign in without a valid cookie", async () => {
		for (const init of [{}, withCookie("bad")]) {
			const r = await get("/dashboard", init);
			expect(r.status).toBe(302);
			expect(r.headers.get("Location")).toBe("/");
		}
	});

	it("serves the page with repowire-web's headers", async () => {
		const r = await get("/dashboard", withCookie(newKey()));
		expect(r.status).toBe(200);
		expect((await r.text()).toLowerCase()).toContain("<html");
		expect(r.headers.get("Cache-Control")).toBe("no-cache, must-revalidate");
		expect(r.headers.get("X-Frame-Options")).toBe("DENY");
		expect(r.headers.get("Content-Security-Policy")).toContain("frame-ancestors 'none'");
	});

	it("serves the favicon to GET and HEAD, as an icon", async () => {
		for (const method of ["GET", "HEAD"]) {
			const r = await get("/favicon.ico", { method });
			expect(r.status).toBe(200);
			expect(r.headers.get("Content-Type")).toBe("image/vnd.microsoft.icon");
			expect(r.headers.get("X-Content-Type-Options")).toBe("nosniff");
		}
	});

	it("never marks a missing chunk immutable, so a deploy cannot pin a 404", async () => {
		const r = await get("/_next/static/chunks/missing-" + crypto.randomUUID() + ".js");
		expect(r.status).toBe(404);
		expect(r.headers.get("Cache-Control") ?? "").not.toContain("immutable");
	});
});
