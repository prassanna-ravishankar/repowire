// Lane C, built ahead of the OAuth decision: the consent page, byte for byte
// as the Go relay renders it, and the front of its POST.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import { CONSENT_DEVICE_KEY, consentPage } from "../src/oauth/consent";
import golden from "../src/oauth/consent-golden.json";
import { oauthRoutes } from "../src/oauth/routes";

const ISSUER = "https://relay.test";

describe("consent page", () => {
	it("renders every case exactly as the Go relay's template does", () => {
		expect(golden.length).toBeGreaterThan(0);
		for (const c of golden) {
			const v = c.view as Record<string, unknown>;
			const page = consentPage({
				name: String(v.Name),
				redirect: String(v.Redirect),
				request: String(v.Request),
				loggedIn: Boolean(v.LoggedIn),
				write: Boolean(v.Write),
				error: v.Error === undefined ? undefined : String(v.Error),
			});
			expect(page, c.name).toBe(c.rendered);
		}
	});

	it("refuses a device key in Go's words", () => {
		const view = golden.find((c) => c.name === "device key refused")?.view as Record<string, unknown> | undefined;
		expect(view?.Error).toBe(CONSENT_DEVICE_KEY);
	});

	it("asks for the relay secret only when signed out, and never echoes markup", () => {
		const signedOut = consentPage({ name: "<b>x</b>", redirect: "https://c.example/cb", request: "r", loggedIn: false, write: false });
		expect(signedOut).toContain('name="relay_secret"');
		expect(signedOut).not.toContain("<b>x</b>");
		const signedIn = consentPage({ name: "C", redirect: "https://c.example/cb", request: "r", loggedIn: true, write: true });
		expect(signedIn).not.toContain('name="relay_secret"');
		expect(signedIn).toContain("send messages and work requests");
	});
});

describe("POST /oauth/authorize", () => {
	const consent = oauthRoutes.find((r) => r.method === "POST" && r.pattern.pathname === "/oauth/authorize")!;

	function post(body: string, init: { query?: string; type?: string; origin?: string; issuer?: string } = {}): Promise<Response> {
		const url = new URL(ISSUER + "/oauth/authorize" + (init.query ?? ""));
		const headers: Record<string, string> = { "Content-Type": init.type ?? "application/x-www-form-urlencoded" };
		if (init.origin !== undefined) headers.Origin = init.origin;
		const request = new Request(url, { method: "POST", headers, body });
		return consent.handle(request, { ...(env as Env), OAUTH_KEY: "test-oauth-key", OAUTH_ISSUER: "issuer" in init ? init.issuer : ISSUER }, url);
	}

	async function refusal(r: Response) {
		return { status: r.status, body: await r.json(), cache: r.headers.get("Cache-Control"), csp: r.headers.get("Content-Security-Policy") };
	}

	it("refuses a form it cannot read, as Go's parseOAuthForm does", async () => {
		const invalid = { status: 400, body: { error: "invalid_request", error_description: "Invalid form" } };
		for (const [name, r] of [
			["query string", await post("decision=allow", { query: "?decision=allow" })],
			["over 16 KiB", await post("decision=allow&pad=" + "x".repeat(16 << 10))],
			["bad escape", await post("decision=allow&request=%zz")],
			["semicolon", await post("decision=allow;request=x")],
		] as const) {
			expect(await refusal(r), name).toMatchObject(invalid);
		}
	});

	it("refuses another origin and an unset issuer, and takes its own or none", async () => {
		const refused = await refusal(await post("decision=allow", { origin: "https://evil.example" }));
		expect(refused).toMatchObject({ status: 403, body: { error: "access_denied", error_description: "Invalid origin" } });
		expect((await post("decision=allow", { origin: "https://relay.test", issuer: undefined })).status).toBe(403);
		// Past the origin check, the next refusal is the missing request.
		expect((await post("decision=allow", { origin: ISSUER })).status).toBe(400);
		expect((await post("decision=allow", { origin: "" })).status).toBe(400);
	});

	it("asks for a decision, and reads a non-form body as an empty form", async () => {
		const choose = { status: 400, body: { error: "invalid_request", error_description: "Choose allow or deny" } };
		expect(await refusal(await post("decision=maybe"))).toMatchObject(choose);
		expect(await refusal(await post(""))).toMatchObject(choose);
		expect(await refusal(await post('{"decision":"allow"}', { type: "application/json" }))).toMatchObject(choose);
	});

	it("refuses a request it did not seal, with the OAuth headers", async () => {
		for (const decision of ["allow", "deny"]) {
			const r = await refusal(await post(`request=abc&decision=${decision}&relay_secret=rw_x`));
			expect(r, decision).toEqual({
				status: 400,
				body: { error: "invalid_request", error_description: "Authorization expired or browser session changed" },
				cache: "no-store",
				csp: "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'",
			});
		}
	});

	it("refuses a consent GET that is not Go's shape of request", async () => {
		const url = new URL(ISSUER + "/oauth/authorize?response_type=code");
		const get = oauthRoutes.find((r) => r.method === "GET" && r.pattern.pathname === "/oauth/authorize")!;
		const r = await get.handle(new Request(url), { ...(env as Env), OAUTH_KEY: "test-oauth-key", OAUTH_ISSUER: ISSUER }, url);
		expect(r.status).toBe(400);
		expect(await r.json()).toEqual({ error: "invalid_request", error_description: "Require code, S256 PKCE, relay MCP resource and supported scopes" });
	});
});
