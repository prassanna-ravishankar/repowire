// Lane B: keys, pairing, devices and shares. A known path asked with another
// method is 405, as Go's ServeMux answers it.
import { type Handler, type Route, notBuilt, route } from "../route";
import { methodNotAllowed } from "./http";
import { listDevices, register, revokeDevice, revokePrevious, rotate } from "./keys";

// paths lists each path's handlers by method; the 405 for the rest follows.
function paths(table: Record<string, Record<string, Handler>>): Route[] {
	return Object.entries(table).flatMap(([pathname, methods]) => {
		const allow = Object.keys(methods).flatMap((m) => (m === "GET" ? ["GET", "HEAD"] : [m])).join(", ");
		const served = Object.entries(methods).flatMap(([method, handle]) => (method === "GET" ? [route("GET", pathname, handle), route("HEAD", pathname, handle)] : [route(method, pathname, handle)]));
		return [...served, route("*", pathname, async () => methodNotAllowed(allow))];
	});
}

export const apiRoutes: Route[] = [
	...paths({
		"/api/v1/register": { POST: register },
		"/api/v1/keys/rotate": { POST: rotate },
		"/api/v1/keys/revoke-previous": { POST: revokePrevious },
		"/api/v1/devices": { GET: listDevices },
		"/api/v1/devices/:key_id": { DELETE: revokeDevice },
	}),
	route("*", "/api/v1/*", notBuilt("B (pairing, shares)")),
	route("*", "/s/*", notBuilt("B (shares)")),
	route("*", "/d/*", notBuilt("B (legacy token tunnel)")),
];
