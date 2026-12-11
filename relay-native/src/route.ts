// A route: a method and path pattern, and the handler that owns it. Each lane
// owns one module of routes (tunnel/, api/, oauth/, push/, dashboard/), and
// index.ts only composes them, so lanes never edit the same table.
import type { Env } from "./tenant";

export type Handler = (request: Request, env: Env, url: URL) => Promise<Response>;

export interface Route {
	method: string; // "*" for any
	pattern: URLPattern;
	handle: Handler;
}

export function route(method: string, pathname: string, handle: Handler): Route {
	return { method, pattern: new URLPattern({ pathname }), handle };
}

// notBuilt answers for a surface its lane has not built yet: loud, and named.
export function notBuilt(lane: string): Handler {
	return async () => Response.json({ error: "not_implemented", lane }, { status: 501 });
}
