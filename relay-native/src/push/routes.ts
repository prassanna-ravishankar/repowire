// Lane D: the relay's one push route. Every other /push/* path (the app's
// POST /push/devices and DELETE /push/devices/{token}) tunnels to the daemon,
// as in the Go relay, and the Tenant shows it to observeRegistration.
import { type APIKey, requestKey, validate } from "../keys";
import { type Route, route } from "../route";
import type { Env } from "../env";
import { goError as detail, goJSON } from "../wire";
import { normalToken, verifyChallenge } from "./store";

export const pushRoutes: Route[] = [route("POST", "/push/devices/verify", verifyDevice)];

// verifyDevice completes a possession challenge: the app echoes the nonce its
// device received, under the relay key that registered it.
async function verifyDevice(request: Request, env: Env): Promise<Response> {
	// The key's tenant is validate()'s: a paired device's key and a rotated
	// key's successor live in the tenant that minted them, not under their
	// own hash, and that is where the registration stored its challenge.
	let key: APIKey | null;
	try {
		key = await validate(env, requestKey(request), request);
	} catch (e) {
		console.error(`relay: key registry: ${e}`);
		return detail(503, "key registry unavailable");
	}
	if (!key) return detail(401, "Invalid API key");
	let req: { token?: unknown; nonce?: unknown };
	try {
		req = await request.json();
	} catch {
		return detail(400, "token and nonce are required");
	}
	if (typeof req?.nonce !== "string" || !req.nonce || (req.token != null && typeof req.token !== "string")) {
		return detail(400, "token and nonce are required");
	}
	const token = normalToken((req.token as string | undefined) ?? "");
	if (!(await verifyChallenge(env.RELAY_DB, token, req.nonce, key.tenant, key.hash))) {
		return detail(403, "no matching challenge for this device");
	}
	return goJSON(200, { bound: true, ok: true }); // a Go map: keys sorted
}
