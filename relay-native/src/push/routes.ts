// Lane D: the relay's one push route. Every other /push/* path (the app's
// POST /push/devices and DELETE /push/devices/{token}) tunnels to the daemon,
// as in the Go relay, and the Tenant shows it to observeRegistration.
import { requestKey, secretHash, tenantOf } from "../keys";
import { type Route, route } from "../route";
import type { Env } from "../env";
import { normalToken, verifyChallenge } from "./store";

export const pushRoutes: Route[] = [route("POST", "/push/devices/verify", verifyDevice)];

const detail = (status: number, text: string) => Response.json({ detail: text }, { status });

// verifyDevice completes a possession challenge: the app echoes the nonce its
// device received, under the relay key that registered it.
async function verifyDevice(request: Request, env: Env): Promise<Response> {
	const key = requestKey(request);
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
	if (!(await verifyChallenge(env.RELAY_DB, token, req.nonce, await tenantOf(key), await secretHash(key)))) {
		return detail(403, "no matching challenge for this device");
	}
	return Response.json({ ok: true, bound: true });
}
