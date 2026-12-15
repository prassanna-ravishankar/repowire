// The hosted relay on Cloudflare: the Go relay (`repowire advanced relay start`) in a
// Container, started and fronted by one Durable Object. This Worker holds no
// relay logic. It serves the dashboard's static files the way repowire-web's
// nginx does on GKE (web-image/nginx.conf), and passes everything else,
// WebSocket upgrades included, to the relay with the caller's address vouched
// for by the edge secret (REPOWIRE_RELAY_OAUTH_PROXY_MODE=cloudflare-worker).
import { DurableObject } from "cloudflare:workers";
// The request-log shape both Cloudflare relays write; it lives with the
// native relay, which outlives this one.
import { classify, holdsCapability, logRequest } from "../../../relay-native/src/reqlog";

interface Env {
	RELAY: DurableObjectNamespace<Relay>;
	ASSETS: Fetcher;
	CF_VERSION_METADATA?: WorkerVersionMetadata; // the version-metadata binding: which deploy answered
	// Vars.
	OAUTH_ISSUER: string; // this relay's own URL, e.g. https://<name>.<sub>.workers.dev
	REPLICA_URL: string; // s3://<bucket>/<path>?endpoint=<account>.r2.cloudflarestorage.com
	RESTART_GENERATION: string; // change it to roll the relay with no image or config change
	RELAY_HOLD?: string; // "1": drain and stop the relay, answer 503, start nothing (rollback)
	REQUIRE_REPLICA?: string; // "1": the relay never starts without restoring its replica (production)
	// Secrets.
	EDGE_SECRET: string; // shared with the relay; 32 bytes or more
	LITESTREAM_ACCESS_KEY_ID?: string;
	LITESTREAM_SECRET_ACCESS_KEY?: string;
}

const PORT = 8000;
// basic: 1/4 vCPU and 1 GiB. lite (1/16 vCPU, 256 MiB) wedged under the
// conformance suite's 8 concurrent 10 MiB transfers (2026-12-13), a load one
// tenant's body budget allows. The size is part of the launch fingerprint, so
// changing it is a deploy that rolls the relay. Custom sizes need at least 1 vCPU.
const INSTANCE = "basic";
const EDGE_SECRET_HEADER = "X-Repowire-Edge-Secret";
// The request's real path and query, from the Worker to the Relay object,
// which restores them for the container alone. The object's own request has
// the route's template as its URL: Workers Logs attaches an invocation's URL
// to every console event (a drain, a start, a hold), and a raw path or query
// can hold a share id or a relay key. Request headers are not attached to
// those events (checked 2026-12-15; the leak drill re-checks every run).
const REAL_PATH_HEADER = "X-Repowire-Edge-Path";
// How long the container outlives the last request or open socket; the
// longest Cloudflare allows. A stopped relay restarts on the next request,
// restoring its state from the replica.
const INACTIVITY_TIMEOUT_MS = 6 * 60 * 60 * 1000;
// The relay drains in about 8 s and Litestream's final sync is bounded at
// 10 s (litestream.yml); past this the old relay is destroyed.
const DRAIN_MS = 30_000;

// A relay this object did not just start, that fails /health this many times
// in a row (about 30 s), is wedged: drain it and start a fresh one. Without
// this, a running but unresponsive relay is never replaced (2026-12-13: a
// load test wedged the shadow until the next deploy).
const WEDGED_AFTER = 25;
const SIGTERM = 15;
const LAUNCH_KEY = "launch"; // DO storage: fingerprint of the running launch
// DO storage: the start backoff (StartBackoff). Kept in storage, not only in
// the instance, because an evicted object comes back empty: in memory alone
// the backoff reset on every eviction (15 starts from 19 requests in 5 min,
// stage-1 prereq 3).
const BACKOFF_KEY = "start_backoff";

// StartBackoff is the run of failed starts of one launch. A stored one whose
// fingerprint is not this launch's is ignored: a new version starts fresh.
interface StartBackoff {
	failures: number; // starts in a row whose relay exited before it was ready
	retryAt: number; // no start before this time (ms)
	fingerprint: string; // the launch they failed
}
// The placeholder wrangler.jsonc commits in REPLICA_URL; the real value comes
// from --var at deploy. A deploy that forgot it holds rather than start a
// relay whose Litestream cannot reach its replica.
const REPLICA_PLACEHOLDER = "ACCOUNT_ID";
// A relay that exits before it answers /health (a failed restore: with
// REQUIRE_REPLICA a missing or unreachable replica stops it) is started again
// on a request after a backoff: 5 s, doubling, at most 5 min. Until then
// requests get 503. Requests drive it, so a relay is never left dead.
const START_BACKOFF_MS = 5_000;
const START_BACKOFF_MAX_MS = 5 * 60_000;

// StartFailed is a start whose relay exited before it was ready.
class StartFailed extends Error {}

// The same headers repowire-web sends (web-image/security-headers.conf).
const SECURITY_HEADERS: Record<string, string> = {
	"X-Content-Type-Options": "nosniff",
	"Referrer-Policy": "strict-origin-when-cross-origin",
	"Permissions-Policy": "interest-cohort=()",
	"X-Frame-Options": "DENY",
	"Content-Security-Policy":
		"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; script-src 'self' 'unsafe-inline'; connect-src 'self'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'",
	"X-Repowire-Served-By": "repowire-web",
};

function hasCookie(request: Request, name: string): boolean {
	return (request.headers.get("Cookie") ?? "")
		.split(";")
		.some((part) => {
			const [key, ...value] = part.trim().split("=");
			return key === name && value.join("=") !== "";
		});
}

// dashboardAsset answers the paths repowire-web owns on the relay's host, or
// null for the relay's own.
async function dashboardAsset(request: Request, env: Env): Promise<Response | null> {
	const url = new URL(request.url);
	const path = url.pathname;
	let cache: string | undefined;
	if (path === "/dashboard") {
		// A static page: its data comes from relay calls, which check the
		// cookie themselves. Only a browser with no cookie at all is sent to
		// sign in here, as nginx does.
		if (!hasCookie(request, "rw_token")) {
			return new Response(null, { status: 302, headers: { Location: "/" } });
		}
		// Assets resolve /dashboard to dashboard.html themselves.
		cache = "no-cache, must-revalidate";
	} else if (path.startsWith("/_next/static/")) {
		cache = "public, max-age=31536000, immutable";
	} else if (!(path.startsWith("/brand/") || path === "/favicon.ico")) {
		return null;
	}
	const asset = await env.ASSETS.fetch(new Request(url, request));
	const response = new Response(asset.body, asset);
	for (const [name, value] of Object.entries(SECURITY_HEADERS)) {
		response.headers.set(name, value);
	}
	// Only a file that exists gets its cache rule: a year-long immutable 404
	// would pin a chunk missing mid-deploy in browsers for a year.
	if (cache && asset.ok) {
		response.headers.set("Cache-Control", cache);
	}
	return response;
}

export default {
	async fetch(request: Request, env: Env): Promise<Response> {
		const startedAt = Date.now();
		const version = env.CF_VERSION_METADATA?.id ?? "";
		let response: Response;
		try {
			response = await route(request, env);
		} catch (error) {
			// The error itself is not logged: it may quote the request.
			logRequest(request, 500, "exception", startedAt, version);
			if (holdsCapability(new URL(request.url))) {
				// Answered, not thrown: the platform's exception event would
				// carry this URL, and with it the capability.
				return new Response("relay: internal error\n", { status: 500, headers: { "Cache-Control": "no-store" } });
			}
			throw error;
		}
		logRequest(request, response.status, "ok", startedAt, version);
		if (response.webSocket) {
			return response; // a 101 keeps its own headers
		}
		const marked = new Response(response.body, response);
		marked.headers.set("X-Repowire-Relay", "cloudflare"); // which relay answered, during a cutover
		return marked;
	},
} satisfies ExportedHandler<Env>;

async function route(request: Request, env: Env): Promise<Response> {
	const asset = await dashboardAsset(request, env);
	if (asset) {
		return asset;
	}
	const headers = new Headers(request.headers);
	// Set, never appended: a caller's own copy of the header is replaced,
	// and the relay drops it at its door either way.
	headers.set(EDGE_SECRET_HEADER, env.EDGE_SECRET);
	// Set, never appended, for the same reason: a client cannot choose the
	// path the container sees.
	const url = new URL(request.url);
	headers.set(REAL_PATH_HEADER, url.pathname + url.search);
	const templated = new URL(classify(url.pathname).template, url);
	return env.RELAY.getByName("relay").fetch(new Request(templated, new Request(request, { headers })));
}

// Relay owns the one relay container, and is the only thing that starts or
// stops it. Deploys never replace a running container under the
// durable_object scheduling policy, and its env is fixed when it starts, so
// Relay rolls it itself: when the launch it wants (image and env) differs
// from the one running, it drains the old relay (SIGTERM: daemons get 1012,
// Litestream makes its final sync), waits for it to exit, and only then
// starts the new one. One relay at a time means one writer of the replica.
//
// Every change to the container (start, and a drain for a changed launch, a
// wedge or a hold) is a transition made by settle(), one at a time, and
// requests that want the same end state share the transition in flight. So
// a running relay gets one SIGTERM, however many requests arrive while it
// drains: a second one interrupts Litestream's final sync (2026-12-15 hold
// drill), and the entrypoint ignores repeats for the platform's own.
type Want = "running" | "held";

export class Relay extends DurableObject<Env> {
	private transition: { want: Want; done: Promise<void> } | undefined;
	private monitoring: Promise<void> | undefined;
	private running: string | undefined; // fingerprint of the launch now running
	// The stored backoff for this launch, read on the instance's first
	// request. This object is its only writer, so after that the instance's
	// copy is the stored one.
	private backoff: StartBackoff | undefined;
	private backoffRead = false;
	private placeholderLogged = false;

	constructor(ctx: DurableObjectState, env: Env) {
		super(ctx, env);
		const container = ctx.container;
		if (container?.running) {
			void ctx.blockConcurrencyWhile(async () => {
				this.running = await ctx.storage.get<string>(LAUNCH_KEY);
				await container.setInactivityTimeout(INACTIVITY_TIMEOUT_MS);
			});
			this.observeExit();
		}
	}

	async fetch(request: Request): Promise<Response> {
		// Only the ingress calls this object, and it always sets the header:
		// without it there is no real path to give the relay, so fail loud
		// rather than send the template, which the relay would 404 quietly.
		const real = request.headers.get(REAL_PATH_HEADER);
		if (real === null) {
			console.error("relay: request without its edge path");
			return new Response("relay: request without its edge path\n", { status: 500 });
		}
		if (this.env.RELAY_HOLD === "1") {
			// Held: no relay runs, so nothing writes the replica (a rollback
			// is moving the data elsewhere). Daemons retry on 503.
			await this.settle("held");
			return new Response("relay held\n", { status: 503, headers: { "Retry-After": "30" } });
		}
		if (this.env.REPLICA_URL.includes(REPLICA_PLACEHOLDER)) {
			// Never the value: only the var's name and what is wrong with it.
			if (!this.placeholderLogged) {
				this.placeholderLogged = true;
				console.error(`relay held: REPLICA_URL still holds the ${REPLICA_PLACEHOLDER} placeholder; deploy with --var REPLICA_URL:<the replica>`);
			}
			await this.settle("held");
			return new Response("relay held: no replica configured\n", { status: 503, headers: { "Retry-After": "30" } });
		}
		await this.readBackoff();
		const wait = (this.backoff?.retryAt ?? 0) - Date.now();
		if (wait > 0) {
			return startFailedResponse(wait);
		}
		try {
			await this.settle("running");
		} catch (error) {
			if (error instanceof StartFailed) {
				return startFailedResponse((this.backoff?.retryAt ?? 0) - Date.now());
			}
			throw error;
		}
		// The container gets the real path and query back (route, above);
		// the header goes no further.
		// Assigned onto a fixed origin, never parsed as a URL: a path such as
		// //host/x stays a path.
		const query = real.indexOf("?");
		const url = new URL("http://relay");
		url.pathname = query < 0 ? real : real.slice(0, query);
		url.search = query < 0 ? "" : real.slice(query);
		const forwarded = new Request(url, request);
		forwarded.headers.delete(REAL_PATH_HEADER);
		forwarded.headers.delete("Host");
		return this.ctx.container!.getTcpPort(PORT).fetch(forwarded);
	}

	// settle brings the container to `want`. A transition to the same end
	// state already in flight is shared; another waits for the one in flight
	// to finish, whatever its outcome, so two never touch the container at once.
	private settle(want: Want): Promise<void> {
		if (this.transition?.want === want) {
			return this.transition.done;
		}
		const before = this.transition?.done.catch(() => undefined) ?? Promise.resolve();
		const done: Promise<void> = before
			.then(() => (want === "held" ? this.hold() : this.ensureRelay()))
			.finally(() => {
				if (this.transition?.done === done) {
					this.transition = undefined;
				}
			});
		this.transition = { want, done };
		return done;
	}

	private async hold(): Promise<void> {
		if (this.ctx.container!.running) {
			console.log("relay held: draining the running relay");
			await this.drain();
		}
	}

	// ensureRelay returns once the wanted relay answers /health, replacing a
	// running one launched differently. A draining relay answers 503 until it
	// exits; the next one starts only then.
	private async ensureRelay(): Promise<void> {
		const container = this.ctx.container!;
		const launch = await this.launch();
		if (container.running && this.running !== launch.fingerprint) {
			console.log("relay launch changed: draining the running relay");
			await this.drain();
		}
		let lastError: unknown;
		let started = false; // whether this call started the relay it is waiting for
		let failures = 0;
		for (let attempt = 0; attempt < 150; attempt++) {
			if (!started && failures >= WEDGED_AFTER && container.running) {
				console.error(`relay wedged: /health failed ${failures} times in a row; draining and restarting it`, lastError);
				await this.drain();
			}
			if (started && !container.running) {
				// The relay this call started exited before it was ready.
				const failures = (this.backoff?.failures ?? 0) + 1;
				const backoff = Math.min(START_BACKOFF_MS * 2 ** (failures - 1), START_BACKOFF_MAX_MS);
				this.backoff = { failures, retryAt: Date.now() + backoff, fingerprint: launch.fingerprint };
				await this.ctx.storage.put(BACKOFF_KEY, this.backoff);
				const replica = this.env.REQUIRE_REPLICA && this.env.REQUIRE_REPLICA !== "0" ? " (REQUIRE_REPLICA is set: a replica that cannot be restored stops it)" : "";
				console.error(`relay start failed: the relay exited before it was ready${replica}; start attempt ${failures}, next in ${Math.round(backoff / 1000)} s`);
				throw new StartFailed("relay exited before it was ready");
			}
			if (!container.running) {
				started = true;
				container.start({ image: launch.image, instance: INSTANCE, enableInternet: true, env: launch.env });
				this.running = launch.fingerprint;
				await this.ctx.storage.put(LAUNCH_KEY, launch.fingerprint);
				this.observeExit();
				await container.setInactivityTimeout(INACTIVITY_TIMEOUT_MS);
			}
			try {
				const response = await container.getTcpPort(PORT).fetch("http://relay/health", { signal: AbortSignal.timeout(1000) });
				await response.body?.cancel();
				if (response.ok) {
					if (this.backoff) {
						if (started) {
							console.log(`relay started after ${this.backoff.failures} failed start attempts`);
						}
						this.backoff = undefined;
						await this.ctx.storage.delete(BACKOFF_KEY);
					}
					return;
				}
				lastError = new Error(`relay /health answered ${response.status}`);
			} catch (error) {
				lastError = error;
			}
			failures++;
			await scheduler.wait(200);
		}
		throw new Error("relay did not become ready on port 8000", { cause: lastError });
	}

	// readBackoff reads the stored start backoff once per instance, keeping it
	// only when it is this launch's.
	private async readBackoff(): Promise<void> {
		if (this.backoffRead) {
			return;
		}
		const stored = await this.ctx.storage.get<StartBackoff>(BACKOFF_KEY);
		if (stored) {
			const { fingerprint } = await this.launch();
			if (stored.fingerprint === fingerprint) {
				this.backoff = stored;
			} else {
				await this.ctx.storage.delete(BACKOFF_KEY); // another launch's: this one starts fresh
			}
		}
		this.backoffRead = true;
	}

	// launch is the relay this deploy wants: the image and env it starts
	// with, and a fingerprint of both (secrets enter it only hashed).
	private async launch(): Promise<{ image: string; env: Record<string, string>; fingerprint: string }> {
		const container = this.ctx.container!;
		const env: Record<string, string> = {
			// Litestream reaches R2 over the S3 API (enableInternet).
			REPLICA_URL: this.env.REPLICA_URL,
			REPOWIRE_RELAY_OAUTH_ISSUER: this.env.OAUTH_ISSUER,
			REPOWIRE_RELAY_OAUTH_PROXY_MODE: "cloudflare-worker",
			REPOWIRE_RELAY_EDGE_SECRET: this.env.EDGE_SECRET,
			RESTART_GENERATION: this.env.RESTART_GENERATION,
		};
		// Only when set, so a Worker without it (the shadow) keeps its launch
		// fingerprint and a deploy of this change does not roll its relay.
		if (this.env.REQUIRE_REPLICA !== undefined) {
			env.REQUIRE_REPLICA = this.env.REQUIRE_REPLICA;
		}
		if (this.env.LITESTREAM_ACCESS_KEY_ID && this.env.LITESTREAM_SECRET_ACCESS_KEY) {
			env.LITESTREAM_ACCESS_KEY_ID = this.env.LITESTREAM_ACCESS_KEY_ID;
			env.LITESTREAM_SECRET_ACCESS_KEY = this.env.LITESTREAM_SECRET_ACCESS_KEY;
		}
		const image = container.images.relay;
		const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(JSON.stringify([image, INSTANCE, env])));
		const fingerprint = [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
		return { image, env, fingerprint };
	}

	// drain stops the running relay gracefully, or after DRAIN_MS for good.
	// Only a transition calls it (settle), so it is never run twice at once.
	private async drain(): Promise<void> {
		const container = this.ctx.container!;
		const exited = container.monitor().catch(() => undefined);
		container.signal(SIGTERM);
		await Promise.race([exited, scheduler.wait(DRAIN_MS)]);
		if (container.running) {
			console.error("relay did not exit after SIGTERM: destroying it");
			await container.destroy("did not drain");
		}
	}

	private observeExit(): void {
		if (this.monitoring) {
			return;
		}
		this.monitoring = this.ctx
			.container!.monitor()
			.then(() => console.log("relay container exited"))
			.catch((error: unknown) => console.error("relay container failed:", error))
			.finally(() => {
				this.monitoring = undefined;
			});
		this.ctx.waitUntil(this.monitoring);
	}
}

function startFailedResponse(waitMs: number): Response {
	const seconds = Math.max(1, Math.ceil(waitMs / 1000));
	return new Response("relay starting: its last start failed\n", { status: 503, headers: { "Retry-After": String(seconds) } });
}
