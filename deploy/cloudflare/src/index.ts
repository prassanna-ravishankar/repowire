// The hosted relay on Cloudflare: the Go relay (`repowire relay start`) in a
// Container, started and fronted by one Durable Object. This Worker holds no
// relay logic. It serves the dashboard's static files the way repowire-web's
// nginx does on GKE (web-image/nginx.conf), and passes everything else,
// WebSocket upgrades included, to the relay with the caller's address vouched
// for by the edge secret (REPOWIRE_RELAY_OAUTH_PROXY_MODE=cloudflare-worker).
import { DurableObject } from "cloudflare:workers";

interface Env {
	RELAY: DurableObjectNamespace<Relay>;
	ASSETS: Fetcher;
	// Vars.
	OAUTH_ISSUER: string; // this relay's own URL, e.g. https://<name>.<sub>.workers.dev
	REPLICA_URL: string; // s3://<bucket>/<path>?endpoint=<account>.r2.cloudflarestorage.com
	// Secrets.
	EDGE_SECRET: string; // shared with the relay; 32 bytes or more
	LITESTREAM_ACCESS_KEY_ID?: string;
	LITESTREAM_SECRET_ACCESS_KEY?: string;
}

const PORT = 8000;
// 1/16 vCPU and 256 MiB; basic (1 GiB) if the soak shows memory pressure.
// Custom sizes need at least 1 vCPU.
const INSTANCE = "lite";
const EDGE_SECRET_HEADER = "X-Repowire-Edge-Secret";
// How long the container outlives the last request or open socket; the
// longest Cloudflare allows. A stopped relay restarts on the next request,
// restoring its state from the replica.
const INACTIVITY_TIMEOUT_MS = 6 * 60 * 60 * 1000;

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
	if (cache) {
		response.headers.set("Cache-Control", cache);
	}
	return response;
}

export default {
	async fetch(request: Request, env: Env): Promise<Response> {
		const asset = await dashboardAsset(request, env);
		if (asset) {
			return asset;
		}
		const headers = new Headers(request.headers);
		// Set, never appended: a caller's own copy of the header is replaced,
		// and the relay drops it at its door either way.
		headers.set(EDGE_SECRET_HEADER, env.EDGE_SECRET);
		return env.RELAY.getByName("relay").fetch(new Request(request, { headers }));
	},
} satisfies ExportedHandler<Env>;

// Relay owns the one relay container. Only it starts the process, and only
// when none is running, so two relays never write the same replica: a
// rollout or crash stops the old process before a request here starts the
// next one.
export class Relay extends DurableObject<Env> {
	private starting: Promise<void> | undefined;
	private monitoring: Promise<void> | undefined;

	constructor(ctx: DurableObjectState, env: Env) {
		super(ctx, env);
		const container = ctx.container;
		if (container?.running) {
			void ctx.blockConcurrencyWhile(() => container.setInactivityTimeout(INACTIVITY_TIMEOUT_MS));
			this.observeExit();
		}
	}

	async fetch(request: Request): Promise<Response> {
		this.starting ??= this.startAndWaitForRelay().finally(() => {
			this.starting = undefined;
		});
		await this.starting;
		const url = new URL(request.url);
		url.protocol = "http:";
		url.host = "relay";
		const forwarded = new Request(url, request);
		forwarded.headers.delete("Host");
		return this.ctx.container!.getTcpPort(PORT).fetch(forwarded);
	}

	// startAndWaitForRelay returns once a relay answers /health. A relay that
	// is draining (a rollout's SIGTERM) answers 503 until it exits; the next
	// one starts only then.
	private async startAndWaitForRelay(): Promise<void> {
		const container = this.ctx.container!;
		let lastError: unknown;
		for (let attempt = 0; attempt < 150; attempt++) {
			if (!container.running) {
				this.startRelay();
			}
			try {
				const response = await container.getTcpPort(PORT).fetch("http://relay/health", { signal: AbortSignal.timeout(1000) });
				await response.body?.cancel();
				if (response.ok) {
					return;
				}
				lastError = new Error(`relay /health answered ${response.status}`);
			} catch (error) {
				lastError = error;
			}
			await scheduler.wait(200);
		}
		throw new Error("relay did not become ready on port 8000", { cause: lastError });
	}

	private startRelay(): void {
		const container = this.ctx.container!;
		const env: Record<string, string> = {
			REPLICA_URL: this.env.REPLICA_URL,
			REPOWIRE_RELAY_OAUTH_ISSUER: this.env.OAUTH_ISSUER,
			REPOWIRE_RELAY_OAUTH_PROXY_MODE: "cloudflare-worker",
			REPOWIRE_RELAY_EDGE_SECRET: this.env.EDGE_SECRET,
		};
		if (this.env.LITESTREAM_ACCESS_KEY_ID && this.env.LITESTREAM_SECRET_ACCESS_KEY) {
			env.LITESTREAM_ACCESS_KEY_ID = this.env.LITESTREAM_ACCESS_KEY_ID;
			env.LITESTREAM_SECRET_ACCESS_KEY = this.env.LITESTREAM_SECRET_ACCESS_KEY;
		}
		container.start({
			image: container.images.relay,
			instance: INSTANCE,
			// Litestream reaches R2 over the S3 API.
			enableInternet: true,
			env,
		});
		this.observeExit();
		void container.setInactivityTimeout(INACTIVITY_TIMEOUT_MS);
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
