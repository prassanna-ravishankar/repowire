// Lane B: keys, pairing, devices and shares. A known path asked with another
// method is 405, as Go's ServeMux answers it.
import { type Handler, type Route, route } from "../route";
import { methodNotAllowed } from "./http";
import { legacyTunnel, listDevices, register, revokeDevice, revokePrevious, rotate } from "./keys";
import { createShare, listShares, revokeShare, shareAsk, shareStream, shareViewer } from "./shares";
import { approvePairing, claimPairing, collectPairing, createPairing, readPairing } from "./pairing";

// paths lists each path's handlers by method; the 405 for the rest follows.
// Every served route comes before every 405, as Go's mux prefers a pattern
// that matches the method: GET /api/v1/pair/claim reads a pairing "claim".
// A 405's Allow lists the methods of every pattern matching the path, as
// Go's does (PUT /api/v1/pair/claim: GET, HEAD, POST).
function paths(table: Record<string, Record<string, Handler>>): Route[] {
	const entries = Object.entries(table).map(([pathname, methods]) => ({ pattern: new URLPattern({ pathname }), pathname, methods }));
	const served = entries.flatMap(({ pathname, methods }) =>
		Object.entries(methods).flatMap(([method, handle]) => (method === "GET" ? ["GET", "HEAD"] : [method]).map((m) => route(m, pathname, handle))),
	);
	const refused = entries.map(({ pathname }) =>
		route("*", pathname, async (_request, _env, url) => {
			const methods = entries.filter((e) => e.pattern.test(url)).flatMap((e) => Object.keys(e.methods).flatMap((m) => (m === "GET" ? ["GET", "HEAD"] : [m])));
			return methodNotAllowed([...new Set(methods)].sort().join(", "));
		}),
	);
	return [...served, ...refused];
}

export const apiRoutes: Route[] = [
	...paths({
		"/api/v1/register": { POST: register },
		"/api/v1/keys/rotate": { POST: rotate },
		"/api/v1/keys/revoke-previous": { POST: revokePrevious },
		"/api/v1/devices": { GET: listDevices },
		"/api/v1/devices/:key_id": { DELETE: revokeDevice },
		"/api/v1/pair": { POST: createPairing },
		"/api/v1/pair/claim": { POST: claimPairing },
		"/api/v1/pair/collect": { POST: collectPairing },
		"/api/v1/pair/:pair_id": { GET: readPairing },
		"/api/v1/pair/:pair_id/approve": { POST: approvePairing },
		"/api/v1/share": { POST: createShare, GET: listShares },
		"/api/v1/share/:share_id": { DELETE: revokeShare },
		"/s/:share_id": { GET: shareViewer },
		"/s/:share_id/stream": { GET: shareStream },
		"/s/:share_id/ask": { POST: shareAsk },
	}),
	route("*", "/d/*", legacyTunnel),
	// Any other /api/v1 path is Go's mux 404 (lane A's views come first).
	route("*", "/api/v1/*", async () => new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" } })),
];
