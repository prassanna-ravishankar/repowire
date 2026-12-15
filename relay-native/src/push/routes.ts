// Lane D: the relay's one push route. Every other /push/* path (the app's
// POST /push/devices and DELETE /push/devices/{token}) tunnels to the daemon,
// as in the Go relay, and the Tenant shows it to observeRegistration.
import { requestKey, validate } from "../keys";
import { type Route, route } from "../route";
import type { Env } from "../env";
import { goError as detail, goJSON } from "../wire";
import { normalToken, verifyChallenge } from "./store";

export const pushRoutes: Route[] = [route("POST", "/push/devices/verify", verifyDevice)];

// verifyDevice completes a possession challenge: the app echoes the nonce its
// device received, under the relay key that registered it. The tenant is the
// key's as validate decides it: a paired device's key belongs to its owner's
// tenant, where the registration's challenge was opened. The binding records
// the key's own hash, so revoking that device drops what it verified.
async function verifyDevice(request: Request, env: Env): Promise<Response> {
	const valid = await validate(env, requestKey(request), request);
	if (!valid) return detail(401, "Invalid API key");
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
	if (!(await verifyChallenge(env.RELAY_DB, token, req.nonce, valid.tenant, valid.hash))) {
		return detail(403, "no matching challenge for this device");
	}
	return goJSON(200, { bound: true, ok: true }); // a Go map: keys sorted
}
