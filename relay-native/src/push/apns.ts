// The APNs sender, a port of relayserver/apns.go: token auth with an ES256
// JWT signed in WebCrypto, and HTTP/2 to Apple through the Worker's fetch
// (G1 proved fetch negotiates it).
import type { PushEnv } from "./env";

const HOSTS: Record<string, string> = { production: "https://api.push.apple.com", sandbox: "https://api.sandbox.push.apple.com" };
const JWT_LIFETIME_MS = 50 * 60_000; // Apple refuses tokens older than an hour
const DEAD_REASONS = new Set(["BadDeviceToken", "Unregistered", "DeviceTokenNotForTopic"]);

export interface Apns {
	topic: string;
	// host is where a device's environment sends; undefined for an unknown one.
	host(environment: string): string | undefined;
	bearer(): Promise<string>;
}

// apnsFrom reads push's config: null when push is off, an error string when
// only part of it is set (Go refuses to start then; a Worker answers it).
export function apnsFrom(env: PushEnv): Apns | null | string {
	const parts = [env.APNS_KEY, env.APNS_TEAM_ID, env.APNS_KEY_ID, env.APNS_TOPIC];
	if (parts.every((p) => !p)) return null;
	if (parts.some((p) => !p)) return "push is misconfigured on this relay: it needs APNS_KEY, APNS_TEAM_ID, APNS_KEY_ID and APNS_TOPIC together";
	const [key, team, keyId, topic] = parts as string[];
	return {
		topic,
		host: (environment) => (environment in HOSTS ? (env.APNS_ENDPOINT ?? HOSTS[environment]) : undefined),
		bearer: () => bearer(key, team, keyId),
	};
}

// One JWT per isolate and key, reused until near Apple's hour, as Go does.
let cached: { id: string; jwt: string; at: number } | null = null;

async function bearer(pem: string, team: string, keyId: string): Promise<string> {
	const id = `${team}/${keyId}`;
	const now = Date.now();
	if (cached?.id === id && now - cached.at < JWT_LIFETIME_MS) return cached.jwt;
	const der = Uint8Array.from(atob(pem.replace(/-----[^-]+-----|\s/g, "")), (c) => c.charCodeAt(0));
	const key = await crypto.subtle.importKey("pkcs8", der, { name: "ECDSA", namedCurve: "P-256" }, false, ["sign"]);
	const unsigned = `${b64url(JSON.stringify({ alg: "ES256", kid: keyId }))}.${b64url(JSON.stringify({ iss: team, iat: Math.floor(now / 1000) }))}`;
	// WebCrypto's ECDSA signature is r||s, 64 bytes: the JWS form, unlike DER.
	const sig = await crypto.subtle.sign({ name: "ECDSA", hash: "SHA-256" }, key, new TextEncoder().encode(unsigned));
	cached = { id, jwt: `${unsigned}.${b64url(new Uint8Array(sig))}`, at: now };
	return cached.jwt;
}

export function b64url(value: string | Uint8Array): string {
	const bytes = typeof value === "string" ? new TextEncoder().encode(value) : value;
	return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

// post sends one push. dead is APNs saying the token will never work again;
// error is any other refusal, spelled as Go spells it ("APNs 403 Reason").
export async function post(apns: Apns, host: string, token: string, pushType: "alert" | "background", payload: unknown, collapseId = ""): Promise<{ dead: boolean; error?: string }> {
	const headers: Record<string, string> = { authorization: `bearer ${await apns.bearer()}`, "apns-topic": apns.topic, "apns-push-type": pushType };
	if (pushType === "background") headers["apns-priority"] = "5"; // Apple requires 5 for background pushes
	const collapse = collapseId.trim();
	if (collapse && collapse.length <= 64) headers["apns-collapse-id"] = collapse;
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
