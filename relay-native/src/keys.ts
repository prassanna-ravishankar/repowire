// Relay keys, as the Go relay reads them (relayserver/tokens.go). A key is
// minted by its owner; any well-formed key is valid, and its tenant is
// "token-" + sha256(key). relay_keys (D1) records only keys whose life changed:
// rotation lineage, expiry and revocation arrive with lane B.

export function validKeyShape(key: string): boolean {
	return key.startsWith("rw_") && key.length >= 10 && key.length <= 512;
}

export async function secretHash(value: string): Promise<string> {
	const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(value));
	return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

export async function tenantOf(key: string): Promise<string> {
	return "token-" + (await secretHash(key));
}

// requestKey finds a request's key where clients send it: a bearer token, the
// X-API-Key header, or the dashboard's rw_token cookie.
export function requestKey(request: Request): string | null {
	const auth = request.headers.get("Authorization");
	const key = auth?.startsWith("Bearer ") ? auth.slice(7) : (request.headers.get("X-API-Key") ?? cookie(request, "rw_token"));
	return key && validKeyShape(key) ? key : null;
}

function cookie(request: Request, name: string): string | null {
	for (const part of (request.headers.get("Cookie") ?? "").split(";")) {
		const [k, ...v] = part.trim().split("=");
		if (k === name) return v.join("=");
	}
	return null;
}
