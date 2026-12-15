// Rehearses the one-time MCP re-sign-in at the native relay switch with the
// real MCP client SDKs (v1 @modelcontextprotocol/sdk, v2 @modelcontextprotocol/client).
// A client keeps what the Go relay gave it (client_id, tokens) in a state file;
// pointed at native on the same URL, it walks whatever path its SDK takes. Each
// step prints as one line: the request (path and status, never a token or a
// code) or what the browser saw. Consent is scripted (the relay secret typed in).
//
//   node resignin.mjs connect --base URL --key KEY --sdk v1|v2 --state FILE [--drop-refresh] [--deny]
//   node resignin.mjs daemon  --base URL --key KEY       (holds a daemon online until killed)
//   node resignin.mjs disconnect --base URL --key KEY --client NAME
//
// Throwaway keys only (rw_resignin-*): never relay.repowire.io, never a real key.

import { readFileSync, writeFileSync, existsSync } from "node:fs";
import { parseArgs } from "node:util";
import WebSocket from "ws";

const { positionals, values: a } = parseArgs({
	allowPositionals: true,
	options: {
		base: { type: "string" }, key: { type: "string" }, sdk: { type: "string", default: "v2" }, state: { type: "string" },
		client: { type: "string", default: "resignin" }, "drop-refresh": { type: "boolean" }, deny: { type: "boolean" },
	},
});
const cmd = positionals[0];
const base = (a.base ?? "").replace(/\/$/, "");
// Only a loopback relay or the native shadow: never production, in code.
const host = URL.canParse(base) ? new URL(base).hostname : "";
const allowed = ["127.0.0.1", "localhost", "[::1]"].includes(host) || /^repowire-relay-native-shadow\.[a-z0-9-]+\.workers\.dev$/.test(host);
if (!allowed) die("--base must be a loopback relay or repowire-relay-native-shadow.<account>.workers.dev");
if (!a.key?.startsWith("rw_resignin-")) die("--key must be a throwaway rw_resignin-* key");

function die(msg) { console.error(msg); process.exit(2); }
function step(...parts) { console.log(parts.join("  ")); }

// Every request the SDK makes, as path and status. A token response names only
// its error code; nothing secret is printed.
const realFetch = globalThis.fetch;
globalThis.fetch = async (input, init) => {
	const req = new Request(input, init);
	const url = new URL(req.url);
	const body = req.method === "POST" && url.pathname === "/oauth/token" ? new URLSearchParams(await req.clone().text()).get("grant_type") : "";
	const res = await realFetch(input, init);
	let note = body ? `grant_type=${body}` : "";
	if (!res.ok && res.headers.get("content-type")?.includes("json")) {
		const err = await res.clone().json().catch(() => ({}));
		if (err.error) note += ` error=${err.error}`;
	}
	step("http", req.method, url.pathname, res.status, note.trim());
	return res;
};

async function sdk(version) {
	if (version === "v1") {
		const { Client } = await import("@modelcontextprotocol/sdk/client/index.js");
		const { StreamableHTTPClientTransport } = await import("@modelcontextprotocol/sdk/client/streamableHttp.js");
		const { UnauthorizedError } = await import("@modelcontextprotocol/sdk/client/auth.js");
		return { Client, StreamableHTTPClientTransport, UnauthorizedError };
	}
	if (version === "v2") return import("@modelcontextprotocol/client");
	die("--sdk is v1 or v2");
}

// The client's persisted credentials, single-slot and round-tripped verbatim,
// as the SDK docs ask (its issuer stamps included).
class Provider {
	constructor(file, name) {
		this.file = file;
		this.s = file && existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {};
		this.redirectUrl = "http://127.0.0.1:8090/callback";
		this.clientMetadata = { client_name: name, redirect_uris: [this.redirectUrl], token_endpoint_auth_method: "none", grant_types: ["authorization_code", "refresh_token"], response_types: ["code"] };
		this.consent = null; // what the browser got at /oauth/authorize
	}
	save() { if (this.file) writeFileSync(this.file, JSON.stringify(this.s, null, 1), { mode: 0o600 }); }
	clientInformation() { return this.s.client; }
	saveClientInformation(c) { step("sdk", "saved a client registration", c.client_id === this.s.client?.client_id ? "(same id)" : "(new id)"); this.s.client = c; this.save(); }
	tokens() { return this.s.tokens; }
	saveTokens(t) { this.s.tokens = t; this.save(); }
	saveCodeVerifier(v) { this.s.verifier = v; this.save(); }
	codeVerifier() { return this.s.verifier; }
	saveDiscoveryState(d) { this.s.discovery = d; this.save(); }
	discoveryState() { return this.s.discovery; }
	invalidateCredentials(scope) {
		step("sdk", `invalidateCredentials(${scope})`);
		if (scope === "all" || scope === "client") delete this.s.client;
		if (scope === "all" || scope === "tokens") delete this.s.tokens;
		if (scope === "all" || scope === "verifier") delete this.s.verifier;
		if (scope === "all" || scope === "discovery") delete this.s.discovery;
		this.save();
	}
	async redirectToAuthorization(url) { this.consent = await browserConsent(url); }
}

// The user's browser: GET the consent page, then allow (or deny) with the
// relay secret typed in. Returns the code and iss, or what stopped it.
async function browserConsent(url) {
	const jar = [];
	const go = async (u, init = {}) => {
		const r = await realFetch(u, { ...init, redirect: "manual", headers: { ...(init.headers ?? {}), Cookie: jar.join("; ") } });
		for (const c of r.headers.getSetCookie()) jar.push(c.split(";")[0]);
		return r;
	};
	const page = await go(url);
	const text = await page.text();
	const request = /name="request" value="([^"]+)"/.exec(text)?.[1];
	step("browser", "GET /oauth/authorize", page.status, request ? `consent page: ${pageText(text)}` : `stopped: ${errorText(text)}`);
	if (page.status !== 200 || !request) return { stopped: page.status };
	const form = new URLSearchParams({ request: unescapeHtml(request), decision: a.deny ? "deny" : "allow", relay_secret: a.key });
	const r = await go(new URL("/oauth/authorize", base), { method: "POST", body: form, headers: { "Content-Type": "application/x-www-form-urlencoded", Origin: base } });
	const loc = r.headers.get("location") ?? "";
	const back = loc ? new URL(loc) : null;
	const body = await r.text();
	step("browser", `POST /oauth/authorize decision=${form.get("decision")}`, r.status, back ? `to callback with ${[...back.searchParams.keys()].join(",")}` : `stopped: ${errorText(body)}`);
	if (r.status !== 303 || !back?.searchParams.get("code")) return { stopped: r.status, error: back?.searchParams.get("error") };
	return { code: back.searchParams.get("code"), iss: back.searchParams.get("iss") ?? undefined, cookie: jar.find((c) => c.startsWith("rw_token=")) };
}

function unescapeHtml(s) { return s.replace(/&#34;|&quot;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&"); }
function pageText(html) {
	const alert = /<p role="alert">(.*?)<\/p>/.exec(html)?.[1];
	const who = /<strong>(.*?)<\/strong>/.exec(html)?.[1];
	const signedIn = html.includes("You are signed in to the relay");
	return `client "${who}", ${signedIn ? "signed in" : "asks for the relay secret"}${alert ? `, alert "${unescapeHtml(alert)}"` : ""}`;
}
function errorText(body) {
	try { const e = JSON.parse(body); return `${e.error}: ${e.error_description}`; } catch { return unescapeHtml(pageText(body)); }
}

async function connect() {
	const { Client, StreamableHTTPClientTransport, UnauthorizedError } = await sdk(a.sdk);
	const provider = new Provider(a.state, a.client);
	if (a["drop-refresh"] && provider.s.tokens) {
		delete provider.s.tokens.refresh_token;
		step("setup", "the stored tokens hold no refresh token");
	}
	step("setup", `sdk ${a.sdk}`, provider.s.client ? "stored client registration" : "no stored client", provider.s.tokens ? "stored tokens" : "no stored tokens");
	const open = async () => {
		const transport = new StreamableHTTPClientTransport(new URL(base + "/mcp"), { authProvider: provider });
		const client = new Client({ name: a.client, version: "1" });
		await client.connect(transport);
		return { client, transport };
	};
	let session;
	try {
		session = await open();
	} catch (err) {
		if (!(err instanceof UnauthorizedError)) throw err;
		const c = provider.consent;
		if (!c?.code) {
			step("result", c?.error ? `refused at consent (${c.error})` : `DEAD END at consent (${c?.stopped ?? "no redirect"})`);
			process.exit(1);
		}
		const transport = new StreamableHTTPClientTransport(new URL(base + "/mcp"), { authProvider: provider });
		await (a.sdk === "v2" ? transport.finishAuth(c.code, c.iss) : transport.finishAuth(c.code));
		session = await open();
	}
	const tools = await session.client.listTools();
	step("result", `tools work (${tools.tools.length} tools)`);
	await session.client.close();
}

// A daemon of the key's account, online, so consent can approve.
async function daemon() {
	const ws = new WebSocket(`${base.replace(/^http/, "ws")}/ws/relay?daemon_id=resignin&install=resignin`, { headers: { Authorization: `Bearer ${a.key}` } });
	ws.on("open", () => step("daemon", "connected"));
	ws.on("message", (raw) => { const m = JSON.parse(raw); if (m.type === "ping") ws.send(JSON.stringify({ type: "pong" })); });
	ws.on("close", (code) => { step("daemon", "closed", code); process.exit(code === 1000 ? 0 : 1); });
	ws.on("error", (e) => die(`daemon: ${e.message}`));
}

// Connected apps, as the signed-in user sees it, then Disconnect on the
// grants named --client.
async function disconnect() {
	let cookie = `rw_token=${a.key}`;
	const page = await realFetch(base + "/oauth/connections", { headers: { Cookie: cookie } });
	// The page's csrf field is this browser's nonce cookie, set with the page.
	for (const c of page.headers.getSetCookie()) cookie += `; ${c.split(";")[0]}`;
	const html = await page.text();
	const csrf = /name="csrf" value="([^"]+)"/.exec(html)?.[1];
	const rows = [...html.matchAll(/<p>(.*?) — (.*?) — expires (.*?)<\/p><input type="hidden" name="grant" value="([^"]+)"/g)];
	step("browser", "GET /oauth/connections", page.status, `${rows.length} connected: ${rows.map((r) => `"${unescapeHtml(r[1])}" (${r[2]})`).join(", ")}`);
	for (const r of rows.filter((r) => unescapeHtml(r[1]) === a.client)) {
		const res = await realFetch(base + "/oauth/connections", { method: "POST", redirect: "manual", headers: { Cookie: cookie, Origin: base, "Content-Type": "application/x-www-form-urlencoded" }, body: new URLSearchParams({ grant: r[4], csrf }) });
		step("browser", `POST /oauth/connections disconnect "${a.client}"`, res.status);
	}
}

const commands = { connect, daemon, disconnect };
if (!commands[cmd]) die(`usage: node resignin.mjs ${Object.keys(commands).join("|")} --base URL --key KEY ...`);
await commands[cmd]();
