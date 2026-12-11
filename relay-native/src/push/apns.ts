// The APNs sender, a port of relayserver/apns.go: token auth with an ES256
// JWT signed in WebCrypto, and HTTP/2 to Apple through the Worker's fetch
// (G1 proved fetch negotiates it).
import type { PushEnv } from "./env";

const HOSTS = new Map([
	["production", "https://api.push.apple.com"],
	["sandbox", "https://api.sandbox.push.apple.com"],
]);
const JWT_LIFETIME_MS = 50 * 60_000; // Apple refuses tokens older than an hour
const DEAD_REASONS = new Set(["BadDeviceToken", "Unregistered", "DeviceTokenNotForTopic"]);

export interface Apns {
	topic: string;
	// host is where a device's environment sends; undefined for an unknown one.
	host(environment: string): string | undefined;
	bearer(): Promise<string>;
}

// apnsFrom reads push's config: null when push is off, an error string when
// it is wrong (Go refuses to start then; a Worker answers it on each push).
export function apnsFrom(env: PushEnv): Apns | null | string {
	const parts = [env.APNS_KEY, env.APNS_TEAM_ID, env.APNS_KEY_ID, env.APNS_TOPIC];
	if (parts.every((p) => !p)) return null;
	if (parts.some((p) => !p)) return "push is misconfigured on this relay: it needs APNS_KEY, APNS_TEAM_ID, APNS_KEY_ID and APNS_TOPIC together";
	// A stub stands in for Apple only on this machine: an endpoint anywhere
	// else would send every device's push, and the provider token, there.
	const stub = env.APNS_ENDPOINT;
	if (stub && !/^http:\/\/(127\.0\.0\.1|localhost)(:\d+)?$/.test(stub)) return "push is misconfigured on this relay: APNS_ENDPOINT is for a local test stub (http://127.0.0.1:PORT) only";
	const [key, team, keyId, topic] = parts as string[];
	return {
		topic,
		host: (environment) => (HOSTS.has(environment) ? (stub ?? HOSTS.get(environment)) : undefined),
		bearer: () => bearer(env.RELAY_DB, key, team, keyId),
	};
}

// One provider token for the whole relay, as Go has one per process. Apple
// throttles a team whose token changes often (TooManyProviderTokenUpdates),
// and every isolate minting its own would do that. The token lives in D1:
// the first isolate to find it stale mints and stores it, a racing one keeps
// whichever was stored first, and each isolate shares one in-flight lookup.
let shared: { id: string; at: number; jwt: Promise<string> } | null = null;

function bearer(db: D1Database, pem: string, team: string, keyId: string): Promise<string> {
	const id = `${team}/${keyId}`;
	if (shared?.id !== id || Date.now() - shared.at >= JWT_LIFETIME_MS) {
		const lookup = currentToken(db, id, pem, team, keyId);
		const entry = { id, at: Date.now(), jwt: lookup.then((t) => t.jwt) };
		shared = entry;
		// The isolate keeps the token until the stored token's age, not its own.
		lookup.then(
			(t) => shared === entry && (entry.at = t.mintedAt),
			() => shared === entry && (shared = null),
		);
	}
	return shared.jwt;
}

async function currentToken(db: D1Database, id: string, pem: string, team: string, keyId: string): Promise<{ jwt: string; mintedAt: number }> {
	const read = () => db.prepare(`SELECT jwt, minted_at AS mintedAt FROM push_provider_tokens WHERE id = ?`).bind(id).first<{ jwt: string; mintedAt: number }>();
	const now = Date.now();
	const stored = await read();
	if (stored && now - stored.mintedAt < JWT_LIFETIME_MS) return stored;
	const jwt = await mint(pem, team, keyId, now);
	await db
		.prepare(`INSERT INTO push_provider_tokens(id, jwt, minted_at) VALUES (?1, ?2, ?3) ON CONFLICT(id) DO UPDATE SET jwt = excluded.jwt, minted_at = excluded.minted_at WHERE minted_at <= ?4`)
		.bind(id, jwt, now, now - JWT_LIFETIME_MS)
		.run();
	return (await read()) ?? { jwt, mintedAt: now };
}

async function mint(pem: string, team: string, keyId: string, now: number): Promise<string> {
	const der = Uint8Array.from(atob(pem.replace(/-----[^-]+-----|\s/g, "")), (c) => c.charCodeAt(0));
	const key = await crypto.subtle.importKey("pkcs8", der, { name: "ECDSA", namedCurve: "P-256" }, false, ["sign"]);
	const unsigned = `${b64url(JSON.stringify({ alg: "ES256", kid: keyId }))}.${b64url(JSON.stringify({ iss: team, iat: Math.floor(now / 1000) }))}`;
	// WebCrypto's ECDSA signature is r||s, 64 bytes: the JWS form, unlike DER.
	const sig = await crypto.subtle.sign({ name: "ECDSA", hash: "SHA-256" }, key, new TextEncoder().encode(unsigned));
	return `${unsigned}.${b64url(new Uint8Array(sig))}`;
}

export function b64url(value: string | Uint8Array): string {
	const bytes = typeof value === "string" ? new TextEncoder().encode(value) : value;
	return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

// post sends one push. dead is APNs saying the token will never work again;
// error is any other refusal, spelled as Go spells it ("APNs 403 Reason").
export async function post(apns: Apns, host: string, token: string, pushType: "alert" | "background", payload: unknown, collapseId = ""): Promise<{ dead: boolean; error?: string }> {
	let headers: Record<string, string>;
	try {
		headers = { authorization: `bearer ${await apns.bearer()}`, "apns-topic": apns.topic, "apns-push-type": pushType };
	} catch (e) {
		return { dead: false, error: `APNs provider token: ${e instanceof Error ? e.message : String(e)}` };
	}
	if (pushType === "background") headers["apns-priority"] = "5"; // Apple requires 5 for background pushes
	const collapse = collapseId.trim();
	if (collapse && new TextEncoder().encode(collapse).length <= 64) headers["apns-collapse-id"] = collapse; // Apple's limit is 64 bytes
	let response: Response;
	try {
		response = await fetch(`${host}/3/device/${token}`, { method: "POST", headers, body: JSON.stringify(payload), signal: AbortSignal.timeout(15_000) });
	} catch (e) {
		return { dead: false, error: `APNs: ${e instanceof Error ? e.message : String(e)}` };
	}
	if (response.status === 200) {
		await response.body?.cancel();
		return { dead: false };
	}
	const reason = String(((await response.json().catch(() => ({}))) as { reason?: unknown }).reason ?? "");
	return DEAD_REASONS.has(reason) ? { dead: true } : { dead: false, error: `APNs ${response.status} ${reason}` };
}
