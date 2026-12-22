// Tenant: one Durable Object per tenant, holding every daemon socket of that
// tenant with the Hibernation API, so an idle tunnel costs nothing and a
// deploy does not drop it (G1). Every routing decision is within one tenant.
//
// The registry is the sockets themselves: each carries its Conn as its
// attachment (kept across hibernation) and its key's hash as a tag, so
// listing daemons, replacing one and ending a key need no table of their own.
import { DurableObject } from "cloudflare:workers";
import { Alarms } from "./alarms";
import { decodeBody, encodeBody } from "./codec";
import type { Env } from "./env";
import * as proto from "./proto.gen";
import { type Conn, RELAY_KEY_ENDS, RELAY_KEY_HASH, RELAY_KEY_RECORDED, goFrame, keyTag, sameMachine } from "./tunnel/conn";
import { DIAL_OP, type KeyUse } from "./tunnel/ops";
import { handlePush, observeRegistration, observesBody } from "./push";
import { seedHome } from "./homes-seed";
import { HomeStore, type HomeView, byString, descriptor, homeOfflineDetail, homeTakenDetail, homeView, ownerOf, parseHello } from "./tunnel/machines";
import { type Answer, MACHINE_DEADLINE_MS, MACHINE_QUEUE, MACHINE_WORKERS, answer, machineResponse, passBody, remotePath, remoteRequest, stringValue } from "./tunnel/crossmachine";
import { Budget } from "./tunnel/budget";
import { type KeyState, RegistryUnavailable, keyStates } from "./keys";
import { byteLength, goError, goJSON, goMarshal, rfc3339Nano } from "./wire";
import { encodeQuery, parseQuery } from "./tunnel/query";
import type { Agent, AgentSpec, BudgetView, Managed, Settled } from "./managed/object";
import { ACCOUNTS, type Grant, UNCEILED, accountGrant } from "./managed/grant";
import { pilotOwner } from "./managed/owner";
import { MANAGED, ManagedSwitch } from "./managed/switch";

// The Go relay's default tunnel deadline (relayserver tunnelDeadline), and
// how long a stream may take to start (streamStartTimeout).
const TUNNEL_TIMEOUT_MS = 30_000;
// The longest a caller may ask the tunnel to wait (maxTunnelTimeout), by the
// header that asks (TunnelTimeoutHeader): long-polling routes outlast 30s.
const TUNNEL_MAX_MS = 90_000;
const TIMEOUT_HEADER = "X-Repowire-Timeout";
// How stale a socket's or stream's view of its key may get (sweep).
const KEY_SWEEP_MS = 60_000;
// What an MCP tool that asks the daemon to wait adds to the tunnel's wait
// (relayserver tunnelWaitMargin).
const TUNNEL_WAIT_MARGIN_MS = 10_000;
const STREAM_START_MS = 10_000;
// Go's StatusServiceRestart and its reason (relayserver restartCloseMsg).
const CLOSE_RESTART = 1012;
// Headers that never reach a daemon: hop-by-hop, the caller's credentials,
// and the Go relay's edge secret, which it drops at its door in every mode.
// The Worker's own headers to the Tenant never pass either, nor the machine
// a request names, which is the relay's to read.
const DROPPED_HEADERS = new Set([
	"host",
	"connection",
	"transfer-encoding",
	"cookie",
	"authorization",
	"x-api-key",
	"x-repowire-edge-secret",
	"x-repowire-machine",
	RELAY_KEY_HASH.toLowerCase(),
	RELAY_KEY_ENDS.toLowerCase(),
	RELAY_KEY_RECORDED.toLowerCase(),
]);
// The header naming the machine a client request is for. EventSource cannot
// send headers, so ?machine= does the same; the header wins.
const MACHINE_HEADER = "X-Repowire-Machine";

// canonicalHeader spells a name as Go's textproto.CanonicalMIMEHeaderKey
// does, which is how the Go relay sends them: the runtime lowercases names,
// and a daemon or client may look one up by its canonical spelling.
function canonicalHeader(name: string): string {
	if (!/^[A-Za-z0-9-]+$/.test(name)) return name; // Go leaves such a name as it is
	return name.toLowerCase().replace(/(^|-)([a-z])/g, (_, dash: string, c: string) => dash + c.toUpperCase());
}

type Frame = Record<string, unknown>;
// What a running cross-machine request is told when its source has gone.
const SOURCE_GONE = "source_gone";
// A request waiting on a daemon, bound to the connection it was sent on: only
// that connection may answer it, and its end fails it (relayserver
// deliverPending, failPendingLocked).
// A stream also names its key, so the key's end closes it (relayserver
// keyUses: a daemon connection and an event stream are a key's long uses).
type Pending = { conn: string; resolve: (frame: Frame) => void; stream?: ReadableStreamDefaultController<Uint8Array>; keyHash?: string; recorded?: boolean };
type Live = { ws: WebSocket; conn: Conn };
// request's answer: the daemon's, with the machine that gave it; or the
// online machines to choose from; or the relay's refusal.
export type MachineAnswer = { machine: string; response: Response } | { machineRequired: string[] } | { refused: Response };
// The methods an MCP tool's call may use.
const REQUEST_METHODS = new Set(["GET", "POST", "PUT", "PATCH", "DELETE"]);

// One request for a daemon, as data (relayserver tunnel's request and path).
type Outbound = { method: string; path: string; query: string; headers: Record<string, string>; body: Uint8Array; deadline: number };
const EMPTY_BODY = new Uint8Array(0);
// A request refused for the body budget (tunnel/budget.ts), tunnel or crossing.
const BUDGET_REFUSAL = "The relay is carrying too much for this account right now; try again shortly";
// One source connection's machine_requests (relayserver machineWork): ids
// admitted (running or waiting), the waiting frames, and for each running one
// the relay's id it went out under, so the source's disconnect can end it.
// A waiting machine_request keeps its frame, and the bytes it holds of the
// body budget (held), until it runs.
type Work = { ws: WebSocket; ids: Set<string>; queue: { frame: Frame; held: number }[]; running: Map<string, string> };

export class Tenant extends DurableObject<Env> {
	// In memory only: a request in flight keeps the object awake, so nothing
	// pending is lost to hibernation.
	private pending = new Map<string, Pending>();
	private readonly alarms!: Alarms; // unset while held: nothing may reach storage
	// Each source connection's machine_requests: those running and waiting.
	private work = new Map<string, Work>();
	// The bodies held by requests waiting on a daemon, tunnel and
	// cross-machine alike (tunnel/budget.ts).
	private budget = new Budget();
	// How long a cross-machine request may take once it runs (a field, so a
	// test can shorten it).
	private machineDeadlineMs = MACHINE_DEADLINE_MS;
	// The tunnel's wait when a request names none (a field, so a test can
	// shorten it).
	private tunnelTimeoutMs = TUNNEL_TIMEOUT_MS;
	private homes!: HomeStore; // unset while held
	// Whether this tenant has the managed machine on (src/managed). Unset while held.
	private readonly pilotSince = Date.now();
	private managed!: ManagedSwitch;

	constructor(ctx: DurableObjectState, env: Env) {
		super(ctx, env);
		// Held: no store is opened and the seed (D1 and storage writes) does
		// not run, so a path that missed its check fails loudly on an unset
		// store instead of writing.
		if (this.held()) return;
		this.homes = new HomeStore(ctx.storage.sql);
		this.managed = new ManagedSwitch(ctx.storage.sql);
		// A home carried over from the Go relay at cutover is in before any
		// hello is settled (lane E, src/homes-seed.ts).
		ctx.blockConcurrencyWhile(() => seedHome(ctx, env.RELAY_DB, this.homes));
		// When each key stops working, for the alarm that closes its sockets.
		this.alarms = new Alarms(ctx);
		// Swept sockets that outlived the last instance (a deploy, an eviction) get
		// their sweep on this wake, whatever woke the object, when no sweep row
		// is armed or no alarm is set (a row left due by a held alarm, which
		// spent the alarm). arm keeps a row's time and points the alarm at the
		// earliest row. The daemon itself sends nothing periodic that wakes the
		// object: its keepalive is a protocol ping the runtime answers
		// (relay/client.go keepalive).
		if (this.swept().size) {
			ctx.blockConcurrencyWhile(async () => {
				if (!this.alarms.pending().some((a) => a.kind === "sweep") || (await ctx.storage.getAlarm()) === null) await this.keepSweeping();
			});
		}
	}

	// The Tenant's three entries, one per kind of request, which the Worker's
	// front door (tunnel/routes.ts) picks after the checks that kind needs; a
	// request's path never picks one.
	//
	// fetch is a daemon's dial and nothing else, at DIAL_OP (tunnel/ops.ts):
	// a client's URL, forwarded, is never that.
	async fetch(request: Request): Promise<Response> {
		if (this.held()) return heldResponse();
		const url = new URL(request.url);
		if (url.origin + url.pathname !== DIAL_OP) return new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain; charset=utf-8" } });
		return this.dial(request, url);
	}

	// tunnelRequest is a client request, buffered through the tunnel to the
	// machine it names, whatever its path: a /ws/relay or stream path that
	// reaches it is buffered too.
	async tunnelRequest(request: Request): Promise<Response> {
		this.refuseHeld();
		const url = new URL(request.url);
		const to = this.requestTarget(request, url);
		if (to instanceof Response) return to;
		return this.tunnel(to, url, request);
	}

	// streamRequest is a client's event stream (relayserver eventsStream).
	// A stream is a long use of its key, like a
	// dial: one that starts in its key's overlap ends with it, even after the
	// key's alarm fired.
	async streamRequest(request: Request, key: KeyUse): Promise<Response> {
		this.refuseHeld();
		const url = new URL(request.url);
		if (!isStream(request.method, url.pathname)) return goError(404, "Not a stream");
		const to = this.requestTarget(request, url);
		if (to instanceof Response) return to;
		if (key.ends > 0) await this.endKey(key.hash, key.ends);
		return this.stream(to, url, key);
	}

	// live is every connected daemon of the tenant, as its socket and Conn.
	// An open socket with no Conn was accepted before the registry existed (a
	// deploy keeps hibernated sockets, G1): it is invisible to every lookup,
	// so it is closed 1012 here, lazily, and its daemon redials into the
	// registry.
	private live(): Live[] {
		const out: Live[] = [];
		for (const ws of this.ctx.getWebSockets()) {
			const conn = ws.deserializeAttachment() as Conn | null;
			if (conn) {
				out.push({ ws, conn });
			} else if (ws.readyState === WebSocket.OPEN) {
				ws.close(CLOSE_RESTART, "relay restarting");
			}
		}
		return out;
	}

	// current reports whether a socket is still its daemon's: between picking
	// it and sending to it, a dial may have replaced it or its key ended.
	private current(to: Live): boolean {
		return (to.ws.deserializeAttachment() as Conn | null)?.id === to.conn.id;
	}

	private connected(daemon: string): Live | undefined {
		return this.live().find((l) => l.conn.daemon === daemon);
	}

	// dial takes a daemon's socket (relayserver relayWebSocket). The Worker
	// authenticated the key and names its hash. Another install holding the id
	// is refused 409; the same install (or one too old to say) replaces its
	// old socket, which closes 4000. Check and accept run with no await
	// between them, so no second dial can slip in: the Go relay's 4009 race
	// close has no counterpart here.
	private async dial(request: Request, url: URL): Promise<Response> {
		// Not a WebSocket handshake: refused before anything is touched, as
		// Go's websocket.Accept refuses it, so it never replaces a daemon.
		if ((request.headers.get("Upgrade") ?? "").toLowerCase() !== "websocket") {
			return new Response('WebSocket protocol violation: Connection header "" does not contain Upgrade\n', {
				status: 426,
				headers: { Upgrade: "websocket", "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" },
			});
		}
		const daemon = url.searchParams.get("daemon_id") ?? "";
		const install = url.searchParams.get("install") ?? "";
		const keyHash = request.headers.get(RELAY_KEY_HASH) ?? "";
		const ends = Number(request.headers.get(RELAY_KEY_ENDS) ?? 0);
		const recorded = request.headers.get(RELAY_KEY_RECORDED) === "1";
		// A key still in its rotation overlap closes the socket when it ends.
		// Armed first, so a failure leaves no socket accepted without it; an
		// end armed for a dial refused below finds no socket and is dropped.
		if (ends > 0) await this.endKey(keyHash, ends);
		// The sweep, for the same reason: no swept socket is accepted unarmed.
		if (recorded) await this.keepSweeping();
		// The hosted machine's id is reserved while managed is on
		// (rfcs/managed-in-the-mesh.md): a daemon named managed would take its
		// requests. Off, the name is any other machine's.
		if (daemon === MANAGED && (await this.managedGrant())) {
			return goJSON(409, {
				detail: `${MANAGED} is this account's hosted machine; give this machine another name (daemon.machine_name in ~/.repowire/config.yaml)`,
				error: proto.RelayMachineTaken,
				machine: daemon,
			});
		}
		const existing = this.connected(daemon);
		if (existing && !sameMachine(existing.conn.install, install)) {
			return goJSON(409, {
				detail: `Another machine is connected as ${daemon}; give this machine another name (its hostname)`,
				error: proto.RelayMachineTaken,
				machine: daemon,
			});
		}
		// Home under another install, offline: refused too (#1582), or the
		// newcomer would be the target of every request for home.
		if (!existing && this.homes.takenFrom(daemon, install)) {
			return goJSON(409, { detail: homeTakenDetail(daemon), error: proto.RelayMachineTaken, home_id: daemon, machine: daemon });
		}
		const [client, server] = Object.values(new WebSocketPair());
		const conn: Conn = { id: crypto.randomUUID(), daemon, install, connectedAt: Date.now(), keyHash, recorded };
		// The attachment first: one over its 16 KiB limit (a daemon_id or
		// install that long) throws, and then no socket has been accepted.
		try {
			server.serializeAttachment(conn);
		} catch {
			return goError(400, "daemon_id or install is too long");
		}
		this.ctx.acceptWebSocket(server, [keyTag(keyHash)]);
		if (existing) {
			// Work sent to the replaced socket fails now, not at its deadline,
			// and it is no longer the daemon's, even before its close lands.
			this.gone(existing.ws);
			existing.ws.close(proto.RelayCloseReplaced, "Replaced by new connection");
		}
		return new Response(null, { status: 101, webSocket: client });
	}

	// daemons is GET /api/v1/daemons: the tenant's connected daemons by id,
	// each a Go map (so its keys sorted: connected_at first).
	async daemons(): Promise<{ connected_at: string; daemon_id: string }[]> {
		this.refuseHeld();
		return this.live()
			.map((l) => l.conn)
			.sort((a, b) => (a.daemon < b.daemon ? -1 : a.daemon > b.daemon ? 1 : 0))
			.map((c) => ({ connected_at: rfc3339Nano(c.connectedAt), daemon_id: c.daemon }));
	}

	// endKey closes every socket dialled with the key whose hash this is,
	// 4001, at `at` (epoch ms; now if it has passed). Lane B calls it on
	// rotation and revocation; a dial with a key in its overlap calls it too.
	// An end only ever moves earlier. A key with an end armed is swept from
	// then on (swept), so the sweep is armed when the key has a use here.
	async endKey(keyHash: string, at: number): Promise<void> {
		this.refuseHeld();
		await this.alarms.arm("endKey", keyHash, at);
		if (this.swept().has(keyHash)) await this.keepSweeping();
	}

	// keyDue is a key's end coming due. The row is a hint and the registry the
	// truth: an endKey can arm here and still be reported failed (a timeout, a
	// lost answer), and the rotation that sent it is then undone, leaving a
	// key that works. So the key is read first, and cut only if it is revoked
	// or its end has passed. A later end is armed instead; no end (an undone
	// rotation) cuts nothing. A registry outage cuts nothing either (a 4001
	// would make a daemon drop a good key) and reads again a minute on; that
	// holds for a revocation's end too, so one that meets an outage right after
	// its write is cut a minute later, while new requests with the key get 503.
	private async keyDue(keyHash: string): Promise<void> {
		let state: KeyState | undefined;
		try {
			state = (await keyStates(this.env, [keyHash])).get(keyHash);
		} catch (e) {
			console.error(`relay: key end ${keyHash.slice(0, 8)}: registry unavailable, its uses kept, read again in a minute: ${e}`);
			await this.alarms.rearm("endKey", keyHash, Date.now() + KEY_SWEEP_MS);
			return;
		}
		if (state && (state.revoked || (state.ends !== null && state.ends <= Date.now()))) this.closeKey(keyHash);
		else if (state && state.ends !== null) await this.alarms.rearm("endKey", keyHash, state.ends);
	}

	async alarm(): Promise<void> {
		// Held: nothing runs and nothing is re-armed (run itself deletes rows).
		// The alarm is spent, but its rows stay: once the hold lifts, the next
		// arm points the alarm at the earliest row again (Alarms.sync), so an
		// overdue key end runs then. A redialling daemon's dial arms; an idle
		// socket's first frame on the new instance arms (sweeping starts false).
		if (this.held()) return;
		await this.alarms.run({ endKey: (keyHash) => this.keyDue(keyHash), sweep: () => this.sweep() });
	}

	// sweep is the backstop for a key end that never reached this object
	// (keys.ts endKey failed every try): once a minute while any key is in use
	// here, every key a socket or a client's stream uses is read again, in one
	// batched read. A revoked or ended key's sockets close 4001 and its streams
	// end; a key that has gained an end gets it armed. A registry that cannot
	// answer ends nothing and the next sweep tries again, since a 4001 for an
	// outage would make a daemon drop a good key. With no key in use it is not
	// re-armed; the next dial or stream with a swept key starts it again.
	private async sweep(): Promise<void> {
		const used = this.swept();
		if (!used.size) return;
		// The next sweep a minute on, replacing this one's row (arm would keep
		// the earlier time, and run would then delete it). Should this throw,
		// run keeps the row and retries it shortly: still armed.
		await this.alarms.rearm("sweep", "", Date.now() + KEY_SWEEP_MS);
		let states: Map<string, KeyState>;
		try {
			states = await keyStates(this.env, [...used]);
		} catch (e) {
			console.error(`relay: key sweep: ${e instanceof RegistryUnavailable ? "registry unavailable, every use kept" : "read failed"}: ${e}`);
			return;
		}
		// Each key on its own: one that fails is logged, and the rest still end.
		const now = Date.now();
		for (const [hash, state] of states) {
			try {
				if (state.revoked || (state.ends !== null && state.ends <= now)) {
					console.log(`relay: key sweep: ${hash.slice(0, 8)} ${state.revoked ? "revoked" : "ended"}, its sockets and streams end`);
					this.closeKey(hash);
				} else if (state.ends !== null) {
					await this.endKey(hash, state.ends);
				}
			} catch (e) {
				console.error(`relay: key sweep: ${hash.slice(0, 8)}: ${e}`);
			}
		}
	}

	// swept is the keys the sweep reads: those in use here that had a registry
	// row when their socket or stream began, or that have an end armed here.
	// The sweep is what makes "cut within a minute" true when a key-ending
	// action's endKey fails (END_ERROR), so every key that can be ended
	// without this Tenant hearing must be in it:
	//   - a key with a row at dial or stream time: recorded;
	//   - a key that had none (an invented key, or a plain key before its
	//     first rotation) gets one only by that first rotation, which delivers
	//     its end here before it succeeds, or is refused and undone (api/keys.ts
	//     rotate). The end's row then puts the key in this set, so a later
	//     revoke-previous whose endKey fails is still cut within a minute.
	// A key with neither changes only by that rotation, so an invented key's
	// socket costs no wake or D1 read while it is held, and a plain key drops
	// out again once its end has fired. Recorded keys are bounded by the limits
	// that mint them (NEW_KEYS, the device cap).
	private swept(): Set<string> {
		const ending = new Set(this.alarms.pending().flatMap((a) => (a.kind === "endKey" ? [a.key] : [])));
		const keys = new Set<string>();
		for (const l of this.live()) if (l.conn.keyHash && (l.conn.recorded !== false || ending.has(l.conn.keyHash))) keys.add(l.conn.keyHash);
		for (const entry of this.pending.values()) if (entry.keyHash && (entry.recorded || ending.has(entry.keyHash))) keys.add(entry.keyHash);
		return keys;
	}

	// keepSweeping arms the next sweep a minute on, unless one is due sooner.
	//
	// A dial arms before it accepts, and a sweep that finds no key in use is
	// not re-armed, so the two must not interleave with the dial's socket
	// missed. They cannot: the arm ends in setAlarm, a storage operation, and
	// the input gate delivers no event (the alarm included) until it is done;
	// the dial's check and accept then follow with no await. So a sweep runs
	// either before the dial arms (the dial's arm then sets a fresh row) or
	// after its socket is accepted (and sees it).
	private keepSweeping(): Promise<void> {
		return this.alarms.arm("sweep", "", Date.now() + KEY_SWEEP_MS);
	}

	// closeKey ends a key now: its sockets close 4001 and its streams end,
	// wherever their daemon dialled from.
	private closeKey(keyHash: string): void {
		for (const ws of this.ctx.getWebSockets(keyTag(keyHash))) {
			const conn = ws.deserializeAttachment() as Conn | null;
			if (!conn) continue; // already replaced or gone
			this.gone(ws);
			ws.close(proto.RelayCloseKeyEnded, "relay key expired or revoked");
		}
		for (const [id, entry] of this.pending) {
			if (entry.keyHash !== keyHash) continue;
			this.pending.delete(id);
			entry.resolve({ type: "key_ended" });
			entry.stream?.close();
			const to = this.live().find((l) => l.conn.id === entry.conn);
			if (to) send(to.ws, { type: proto.RelayStreamCancel, request_id: id });
		}
	}

	// machines is GET /api/v1/machines: the tenant's online machines by id,
	// home marked, and home_id naming home even while it is offline.
	async machines(): Promise<{ machines: Record<string, unknown>[] } & HomeView> {
		this.refuseHeld();
		const home = this.homes.get();
		const rows = this.live()
			.map((l) => l.conn)
			.sort(byString((c) => c.daemon))
			.map((c) => descriptor(c, ownerOf(this.ctx.id), home.machine));
		if (await this.managedGrant()) rows.push(this.managedDescriptor());
		return { machines: rows, ...homeView(home) };
	}

	// setHome is PUT /api/v1/machines/home: the human moves home on purpose,
	// to an online machine with an inbox (one too old to say hello may still
	// be home: capabilities are advice). Answers status and body.
	//
	// install is sent only by the machine naming itself (its daemon adds it).
	// That is how a reinstalled machine, refused at the dial because home's id
	// is held by its old install, takes its home back (#1582): home stays on
	// the id and learns the new install, so the next dial is home coming back.
	// A connected machine of another install under that id is refused, as
	// its dial would be. The install is the caller's word: the boundary is
	// the tenant's key, which could always move home, and the install only
	// keeps two machines with one name apart. The rebind skips the inbox
	// check, as there is no socket to ask; the machine's hello settles home
	// on its next dial, and home is its id either way.
	async setHome(id: string, install = ""): Promise<{ status: number; body: Record<string, string | boolean> }> {
		this.refuseHeld();
		const to = this.connected(id);
		if (to && !sameMachine(to.conn.install, install)) {
			return {
				status: 409,
				body: { detail: `Another machine is connected as ${id}; give this machine another name (its hostname)`, error: proto.RelayMachineTaken, machine: id },
			};
		}
		if (!to && install && this.homes.takenFrom(id, install)) {
			this.homes.put({ ...this.homes.get(), install });
			return { status: 200, body: { home_id: id, ok: true } };
		}
		if (!to) {
			return { status: 404, body: { detail: `Machine ${id} is not connected`, error: "machine_offline", machine: id } };
		}
		if (to.conn.hello && !to.conn.hello.capabilities.includes("inbox")) {
			return { status: 409, body: { detail: `Machine ${id} has no inbox, so it cannot be home` } };
		}
		this.homes.put({ machine: id, install: to.conn.install, seenAt: Math.floor(Date.now() / 1000) });
		this.announceHome(id);
		return { status: 200, body: { home_id: id, ok: true } };
	}

	// onHello records a daemon's descriptor, settles home and tells the daemon
	// whether it is home; when home moved, every machine is told.
	private onHello(ws: WebSocket, conn: Conn, frame: Frame): void {
		const hello = parseHello(frame);
		conn.hello = hello;
		try {
			ws.serializeAttachment(conn);
		} catch (err) {
			// An attachment holds 2 KiB; a hello that large is not a daemon's.
			// The machine stays listed as one too old to say hello.
			console.error(`relay: machine_hello from ${conn.daemon} not kept: ${err}`);
			conn.hello = undefined;
		}
		let settled: { home: string; moved: boolean };
		try {
			settled = this.homes.settle(conn, hello.capabilities.includes("inbox"));
		} catch (err) {
			// The object's storage failed: Go's answer when its home store does.
			console.error(`relay: home for ${conn.daemon} not settled: ${err}`);
			send(ws, { error: "home unavailable", home: false, home_id: "", id: conn.daemon, type: proto.RelayMachineHelloAck });
			return;
		}
		const { home, moved } = settled;
		if (moved) {
			this.announceHome(home);
		} else {
			send(ws, helloAck(conn.daemon, home));
		}
	}

	// announceHome tells each machine whether it is home now.
	private announceHome(home: string): void {
		for (const { ws, conn } of this.live()) {
			send(ws, helloAck(conn.daemon, home));
		}
	}

	// keysInUse is which of these key hashes have a live use here: a daemon
	// socket or a stream (relayserver keyUses.active). Lane B's device list
	// shows a device as connected by it.
	async keysInUse(hashes: string[]): Promise<string[]> {
		this.refuseHeld();
		const used = new Set(this.live().map((l) => l.conn.keyHash));
		for (const entry of this.pending.values()) {
			if (entry.keyHash) used.add(entry.keyHash);
		}
		return hashes.filter((hash) => used.has(hash));
	}

	// hasTarget reports whether a request naming machine ("" for none) has a
	// daemon to go to (relayserver target != nil). Lane B's share viewer and
	// ask answer for an owner that is not connected before they tunnel.
	async hasTarget(machine: string): Promise<boolean> {
		this.refuseHeld();
		return !(this.target(machine.trim()) instanceof Response);
	}

	// shareStream and shareAsk are a share link's only ways to a daemon
	// (relayserver shareStream, shareAsk): fixed requests the relay builds,
	// with no path, query or header of the viewer's, to the share's machine
	// ("" for home). Lane B checks the link and filters the stream; a share is
	// no key's use. They take no share id: it is a guest capability, and a log
	// line here must never hold one (reached over RPC, their events carry no
	// URL either).
	async shareStream(machine: string): Promise<Response> {
		this.refuseHeld();
		const to = this.target(machine.trim());
		if (to instanceof Response) return to;
		console.log(`relay: a share link streams from ${to.conn.daemon}`);
		return this.stream(to, new URL("https://relay/events/stream"), null);
	}

	async shareAsk(machine: string, body: string): Promise<Response> {
		this.refuseHeld();
		const to = this.target(machine.trim());
		if (to instanceof Response) return to;
		console.log(`relay: a share link asks ${to.conn.daemon}`);
		return this.forward(to, { method: "POST", path: "/ask", query: "", headers: { "Content-Type": "application/json" }, body: new TextEncoder().encode(body), deadline: tunnelDeadline(null, this.tunnelTimeoutMs) });
	}

	// request is an MCP tool's call to a daemon (relayserver mcpDaemonCall),
	// lane F's only way to one: a fixed request the relay builds from the
	// tool's own arguments, with no header, cookie or URL of the caller's,
	// buffered whatever the path. path goes into the frame as given (escaped
	// by the tool, as Go's url.PathEscape), query is Go-encoded (tunnel/
	// query.ts encodeQuery), and body is the JSON the tool sends (Go sends
	// "null" for none). waitMs, for a tool that asks the daemon to wait, holds
	// the tunnel that long plus Go's margin.
	//
	// The machine is Go's mcpMachine: the one named, else home, else the only
	// one online; with no home and several online it is the caller's to name
	// (machineRequired, sorted, for Go's "name a machine" text). The answer
	// names the machine that served it.
	async request(machine: string, method: string, path: string, query: string, body: string, waitMs = 0): Promise<MachineAnswer> {
		this.refuseHeld();
		const wrong = requestShapeError(method, path, query);
		if (wrong) return { refused: goError(400, wrong) };
		const named = machine.trim();
		if (!named && !this.homes.get().machine) {
			const online = this.live().map((l) => l.conn.daemon);
			if (online.length > 1) return { machineRequired: [...new Set(online)].sort(byString((id) => id)) };
		}
		const to = this.target(named);
		if (to instanceof Response) return { refused: to };
		const headers: Record<string, string> = { "Content-Type": "application/json" };
		if (waitMs > 0) headers[TIMEOUT_HEADER] = String((waitMs + TUNNEL_WAIT_MARGIN_MS) / 1000);
		const deadline = tunnelDeadline(headers[TIMEOUT_HEADER] ?? null, this.tunnelTimeoutMs);
		const response = await this.forward(to, { method, path, query, headers, body: new TextEncoder().encode(body), deadline });
		return { machine: to.conn.daemon, response };
	}

	// requestTarget is target for a client request: the machine it names by
	// header or ?machine=, which is the relay's, so it leaves the URL before
	// the request is tunnelled.
	private requestTarget(request: Request, url: URL): Live | Response {
		// Go's Header.Get: the first value. The runtime joins a repeated
		// header with ", ", so the first is what precedes the first comma.
		let named = (request.headers.get(MACHINE_HEADER) ?? "").split(",")[0].trim();
		const query = parseQuery(url.search.slice(1));
		const machine = query.get("machine");
		if (machine) {
			if (!named) named = machine[0].trim();
			query.delete("machine");
			url.search = encodeQuery(query); // Go re-encodes the rest: sorted, QueryEscape'd
		}
		return this.target(named);
	}

	// target is the daemon a request goes to (relayserver target): the machine
	// named, else home, else (no home yet, as with daemons too old to say
	// hello) the earliest connected. It never falls back from an offline home
	// to another machine: a write there would land in an inbox that is not the
	// human's. A refusal is the answer to send.
	private target(named: string): Live | Response {
		const live = this.live();
		if (named) {
			return live.find((l) => l.conn.daemon === named) ?? goJSON(404, { detail: `Machine ${named} is not connected`, error: "machine_offline", machine: named });
		}
		if (!live.length) return goError(502, "No daemon connected");
		const home = this.homes.get();
		if (!home.machine) {
			return live.reduce((first, l) => (l.conn.connectedAt < first.conn.connectedAt || (l.conn.connectedAt === first.conn.connectedAt && l.conn.daemon < first.conn.daemon) ? l : first));
		}
		const at = live.find((l) => l.conn.daemon === home.machine);
		if (at) return at;
		const seen = homeView(home).home_seen_at ?? "";
		return goJSON(503, {
			detail: `${homeOfflineDetail(home.machine, seen)} Name one of the online machines, or move home (repowire machines home MACHINE_ID).`,
			error: "home_offline",
			home_id: home.machine,
			...(seen ? { home_seen_at: seen } : {}),
			machines: live.map((l) => l.conn.daemon).sort(),
		});
	}

	private async tunnel(to: Live, url: URL, request: Request): Promise<Response> {
		// Read no further than the limit: a body far past it never sits whole
		// in the object's memory (relayserver reads limit+1 the same way).
		const body = await readCapped(request, proto.RelayFrameLimit);
		if (!body) return bodyTooLarge();
		const headers: Record<string, string> = {};
		for (const [name, value] of request.headers) {
			if (!DROPPED_HEADERS.has(name)) headers[canonicalHeader(name)] = value;
		}
		const deadline = tunnelDeadline(request.headers.get(TIMEOUT_HEADER), this.tunnelTimeoutMs);
		return this.forward(to, { method: request.method, path: url.pathname, query: url.search.slice(1), headers, body, deadline });
	}

	// forward sends one request to a daemon and answers with its reply
	// (relayserver tunnel, from its frame on): every way to a daemon's HTTP
	// ends here, a client's, a share's and an MCP tool's.
	private async forward(to: Live, out: Outbound): Promise<Response> {
		if (out.body.length > proto.RelayFrameLimit) return bodyTooLarge();
		const { deadline } = out;
		const id = crypto.randomUUID();
		// The daemon bounds its local request by the same deadline, so both ends
		// give up together.
		const frame: Frame = { type: proto.RelayHTTPRequest, request_id: id, method: out.method, path: out.path, headers: out.headers, query_string: out.query, timeout_ms: deadline };
		if (out.body.length) frame.body = encodeBody(out.body);
		let text = goFrame(frame);
		delete frame.body;
		// Once encoded, the body is kept only if the push observer reads it on
		// the way back (lane D); after the send the object keeps no copy at all,
		// only the budget hold, which stands for the answer.
		if (!observesBody(out.method, out.path)) out.body = EMPTY_BODY;
		const size = byteLength(text);
		if (size > proto.RelayFrameLimit) {
			// Base64 grows a body by a third: about 12 MiB is the most a request carries.
			return goError(413, `Request is larger than the tunnel carries (${proto.RelayFrameLimit}-byte frames once encoded); send less, such as a smaller attachment`);
		}
		// The body was read with the object open to other events: the socket
		// may have been replaced meanwhile (relayserver addPending refuses then).
		if (!this.current(to)) return goError(502, "Daemon disconnected");
		if (!this.budget.reserve(size)) return goError(429, BUDGET_REFUSAL);
		let response: Frame;
		try {
			const reply = replyBy(deadline, (resolve) => this.pending.set(id, { conn: to.conn.id, resolve }));
			const sent = send(to.ws, frame, text);
			text = "";
			if (!sent) {
				this.pending.delete(id);
				return goError(502, "Failed to reach daemon");
			}
			response = await reply;
			this.pending.delete(id);
		} finally {
			this.budget.release(size);
		}
		if (response.type === "timeout") {
			return goError(504, "Daemon did not respond in time");
		}
		if (response.type !== proto.RelayHTTPResponse) {
			return goError(502, "Daemon disconnected");
		}
		const status = statusOf(response.status);
		// An app's push device registration or delete, seen on its way back (lane D).
		this.ctx.waitUntil(observeRegistration(this.env, { method: out.method, path: out.path, body: out.body }, status, this.ctx.id.name ?? ""));
		// A status that carries no body drops the daemon's, as Go's writer does.
		const bodyless = status === 204 || status === 205 || status === 304;
		return new Response(bodyless ? null : decodeBody(response.body as string | undefined), { status, headers: daemonHeaders(response.headers) });
	}

	private async stream(to: Live, url: URL, key: KeyUse | null): Promise<Response> {
		const id = crypto.randomUUID();
		const entry: Pending = { conn: to.conn.id, resolve: () => {}, keyHash: key?.hash, recorded: key?.recorded };
		const started = new Promise<Frame>((resolve) => {
			entry.resolve = resolve;
		});
		this.pending.set(id, entry);
		if (key?.recorded) await this.keepSweeping();
		const body = new ReadableStream<Uint8Array>({
			start: (controller) => {
				entry.stream = controller;
			},
			cancel: () => {
				if (this.pending.delete(id)) send(to.ws, { type: proto.RelayStreamCancel, request_id: id });
			},
		});
		if (!send(to.ws, { type: proto.RelayStreamRequest, request_id: id, method: "GET", path: url.pathname, headers: {}, query_string: url.search.slice(1) })) {
			this.pending.delete(id);
			return goError(502, "Failed to reach daemon");
		}
		const start = await Promise.race([started, scheduler.wait(STREAM_START_MS).then((): Frame => ({ type: "timeout" }))]);
		if (start.type === "timeout") {
			this.pending.delete(id);
			send(to.ws, { type: proto.RelayStreamCancel, request_id: id });
			return goError(504, "Daemon stream did not start");
		}
		if (start.type !== proto.RelayStreamStart) {
			this.pending.delete(id);
			return goError(502, "Daemon stream failed");
		}
		const status = statusOf(start.status);
		const headers = daemonHeaders(start.headers);
		if (status === 200) headers.set("Content-Type", "text/event-stream");
		headers.set("Cache-Control", "no-cache");
		return new Response(body, { status, headers });
	}

	// onMachineList names the owner's other online machines (machines, the
	// old shape) and describes every one, this one included (descriptors).
	private async onMachineList(ws: WebSocket, conn: Conn, frame: Frame): Promise<void> {
		const managed = !!(await this.managedGrant());
		const home = this.homes.get();
		const conns = this.live()
			.map((l) => l.conn)
			.sort(byString((c) => c.daemon));
		const body = {
			machines: conns
				.filter((c) => c.daemon !== conn.daemon)
				.map((c) => c.daemon)
				.concat(managed ? [MANAGED] : []),
			descriptors: conns.map((c) => descriptor(c, ownerOf(this.ctx.id), home.machine)).concat(managed ? [this.managedDescriptor()] : []),
			...homeView(home),
		};
		send(ws, {}, machineResponse(stringValue(frame.id), { status: 200, body: encodeBody(new TextEncoder().encode(goMarshal(body))) }));
	}

	// onMachineRequest admits a source's request (relayserver machineWork
	// admit): a duplicate id in flight is 409. It runs at once if fewer than
	// 16 of the connection's are running, else waits among at most 64; past
	// that it is 429. Admitted, its body holds its bytes of the body budget
	// until its answer is passed on (tunnel/budget.ts), waiting or running; a
	// body that does not fit is 429 at once.
	private async onMachineRequest(ws: WebSocket, conn: Conn, frame: Frame): Promise<void> {
		const id = stringValue(frame.id);
		if (!id) return;
		let work = this.work.get(conn.id);
		if (!work) this.work.set(conn.id, (work = { ws, ids: new Set(), queue: [], running: new Map() }));
		if (work.ids.has(id)) {
			send(ws, {}, machineResponse(id, answer(409, "request id already in flight")));
			return;
		}
		if (work.running.size >= MACHINE_WORKERS && work.queue.length >= MACHINE_QUEUE) {
			send(ws, {}, machineResponse(id, answer(429, "overloaded, not processed")));
			return;
		}
		const held = byteLength(stringValue(frame.body));
		if (!this.budget.reserve(held)) {
			// The tunnel's words for the same refusal: the caller sees why, and to retry.
			send(ws, {}, machineResponse(id, answer(429, BUDGET_REFUSAL)));
			return;
		}
		work.ids.add(id);
		if (work.running.size >= MACHINE_WORKERS) {
			work.queue.push({ frame, held });
			return;
		}
		// Awaited, with the waiting requests this one's end lets run, so the
		// object stays awake for them.
		for (let next: { frame: Frame; held: number } | undefined = { frame, held }; next; next = this.work.get(conn.id) === work ? work.queue.shift() : undefined) {
			const nextId = stringValue(next.frame.id);
			try {
				let result: Answer;
				try {
					result = await this.cross(work, conn, nextId, next.frame);
				} finally {
					work.running.delete(nextId);
					work.ids.delete(nextId);
				}
				send(ws, {}, machineResponse(nextId, result));
			} finally {
				this.budget.release(next.held);
			}
		}
		if (this.work.get(conn.id) === work && !work.ids.size) this.work.delete(conn.id);
	}

	// cross re-issues a machine_request to the machine it names and waits for
	// its answer, under one deadline that starts now (relayserver forward).
	// The source's body is dropped once the machine has it: from then on the
	// object keeps no copy of it, only its budget hold, which stands for the
	// answer on its way back.
	private async cross(work: Work, src: Conn, sourceId: string, frame: Frame): Promise<Answer> {
		work.running.set(sourceId, "");
		// Taken off the frame first, so no answer below leaves it reachable.
		const body = stringValue(frame.body);
		delete frame.body;
		const machine = stringValue(frame.machine);
		const route = stringValue(frame.path);
		if (!machine || machine === src.daemon) return answer(400, "machine must name another machine");
		if (!remotePath(route)) return answer(403, "only /remote/ paths cross machines");
		return this.crossTo(src.daemon, machine, stringValue(frame.method), route, body, (id) => work.running.set(sourceId, id));
	}

	// crossTo carries one /remote request from machine `from` to `machine`
	// and waits for its answer under one deadline that starts now. A daemon
	// is asked over its socket as remote_request; the managed machine, while
	// this tenant has it on, is asked in process (src/managed), under the
	// same deadline and body limit, and with the same source identity: from
	// is the sending connection's id, never anything the frame said. sent is
	// told the relay id the request runs under, so the source's disconnect
	// ends the wait (dropWork): for a daemon its answer then finds nothing,
	// for managed the work it admitted goes on and the source reads it back.
	private async crossTo(from: string, machine: string, method: string, route: string, body: string, sent: (id: string) => void = () => {}): Promise<Answer> {
		const deadline = Date.now() + this.machineDeadlineMs;
		const id = "mreq_" + crypto.randomUUID().replaceAll("-", "");
		const grant = machine === MANAGED ? await this.managedGrant() : null;
		if (grant) {
			if (byteLength(body) > proto.RelayFrameLimit) return answer(413, "request is larger than the tunnel carries");
			const bytes = decodeBody(body);
			body = "";
			// The wait is a pending entry under the relay id, as a daemon's
			// is, and everything ends it through that entry's resolver: the
			// answer, a failure, the source going away (dropWork) and the
			// deadline. The resolver clears the deadline's timer, so no answer
			// leaves a timer standing; an answer after the entry is gone (the
			// deadline passed, or the source left) is dropped.
			const ended = replyBy(deadline - Date.now(), (resolve) => this.pending.set(id, { conn: MANAGED, resolve }));
			sent(id);
			const settle = (frame: Frame) => this.pending.get(id)?.resolve(frame);
			const failed = (e: unknown): void => {
				console.error(`relay: managed machine failed a ${route} from ${from}: ${e}`);
				settle({ type: "managed_failed" });
			};
			try {
				this.managedStub()
					.remote(from, method, route, bytes, deadline, grant)
					.then((a) => settle({ type: proto.RelayHTTPResponse, status: a.status, body: encodeBody(a.body) }), failed);
			} catch (e) {
				failed(e);
			}
			const response = await ended;
			this.pending.delete(id);
			if (response.type === "timeout") return answer(504, "machine did not respond in time");
			if (response.type === SOURCE_GONE) return answer(502, "source disconnected");
			if (response.type !== proto.RelayHTTPResponse) return answer(502, "managed machine failed");
			return { status: response.status as number, body: response.body as string };
		}
		const to = this.connected(machine);
		if (!to) return answer(404, "machine offline");
		// The body passes through as the source sent it: never decoded here.
		let text = remoteRequest(id, from, method, route, body, deadline);
		body = "";
		if (byteLength(text) > proto.RelayFrameLimit) return answer(413, "request is larger than the tunnel carries");
		const reply = replyBy(deadline - Date.now(), (resolve) => this.pending.set(id, { conn: to.conn.id, resolve }));
		sent(id);
		const ok = send(to.ws, {}, text);
		text = "";
		if (!ok) {
			this.pending.delete(id);
			return answer(502, "machine disconnected");
		}
		const response = await reply;
		this.pending.delete(id);
		if (response.type === "timeout") return answer(504, "machine did not respond in time");
		if (response.type === SOURCE_GONE) return answer(502, "source disconnected");
		if (response.type !== proto.RelayHTTPResponse) return answer(502, "machine disconnected");
		return { status: typeof response.status === "number" ? Math.trunc(response.status) : 200, body: passBody(stringValue(response.body)) };
	}

	// ---- the managed machine (src/managed). Owner mode is independent of
	// the fixture RPCs. No request can set the allowlist.

	// managedGrant is whether this tenant has the hosted machine now, and
	// under what admin ceiling (src/managed/grant.ts): null is off. Read on
	// every gate and never kept, so in accounts mode a row changed by the
	// admin is in force for the next request, with no run cut short: what
	// the machine admitted finishes inside it. In owner and accounts modes a
	// daemon already connected as managed keeps its name and managed stays
	// off until it goes.
	private async managedGrant(): Promise<Grant | null> {
		if (!this.env.MANAGED) return null;
		if (this.env.MANAGED_ENABLED === "owner") {
			return pilotOwner(this.env.MANAGED_OWNER, this.ctx.id.name) && !this.connected(MANAGED) ? UNCEILED : null;
		}
		if (this.env.MANAGED_ENABLED === ACCOUNTS) {
			return this.connected(MANAGED) ? null : accountGrant(this.env.RELAY_DB, ownerOf(this.ctx.id));
		}
		return this.env.MANAGED_ENABLED === "1" && this.managed.on() ? UNCEILED : null;
	}

	// managedStub is this tenant's Managed object; only after managedGrant.
	private managedStub(): DurableObjectStub<Managed> {
		if (!this.env.MANAGED) throw new Error("managed is on with no MANAGED binding");
		return this.env.MANAGED.getByName(ownerOf(this.ctx.id));
	}

	// managedDescriptor is the hosted machine as a GET /api/v1/machines row.
	private managedDescriptor(): Record<string, unknown> {
		return { id: MANAGED, owner: ownerOf(this.ctx.id), kind: MANAGED, backends: [MANAGED], capabilities: {}, home: false, connected_at: rfc3339Nano(this.env.MANAGED_ENABLED === "1" ? this.managed.since() : this.pilotSince) };
	}

	// managedSet turns the managed machine on or off for this tenant. On is
	// refused 409 while a daemon is connected as managed: it would lose its
	// name under it, and its requests would go to the hosted machine.
	async managedSet(on: boolean): Promise<{ status: number; detail?: string }> {
		this.refuseHeld();
		if (this.env.MANAGED_ENABLED !== "1") return { status: 503, detail: "managed is not configured on this relay" };
		if (on && this.connected(MANAGED)) return { status: 409, detail: `a machine is connected as ${MANAGED}; rename it first` };
		this.managed.set(on);
		return { status: 200 };
	}

	async managedCreateAgent(spec: AgentSpec): Promise<{ status: number; agent?: Agent; detail?: string }> {
		this.refuseHeld();
		if (this.env.MANAGED_ENABLED !== "1" || !(await this.managedGrant())) return { status: 503, detail: "managed is off for this account" };
		return this.managedStub().createAgent(spec);
	}

	// managedBudget is the owner's spend caps and what stands against them
	// (src/managed/budget.ts), for the dashboard; managedBudgetSet changes
	// the caps. Both are internal RPCs of this tenant's object, so the owner
	// whose token woke it is the only one who reaches them; no route serves
	// them yet. They work in every mode; in accounts mode the view carries
	// the admin ceiling the grant named.
	async managedBudget(): Promise<{ status: number; budget?: BudgetView; detail?: string }> {
		this.refuseHeld();
		const grant = await this.managedGrant();
		if (!grant) return { status: 503, detail: "managed is off for this account" };
		return { status: 200, budget: await this.managedStub().budget(grant) };
	}

	async managedBudgetSet(patch: unknown): Promise<{ status: number; budget?: BudgetView; detail?: string }> {
		this.refuseHeld();
		const grant = await this.managedGrant();
		if (!grant) return { status: 503, detail: "managed is off for this account" };
		return this.managedStub().budgetSet(patch, grant);
	}

	// managedSettled is the managed machine reporting one of its asks
	// settled to the daemon that sent it, as POST /remote/settled from
	// machine managed. Answers the daemon's status; 404 when it is offline.
	async managedSettled(machine: string, settled: Settled): Promise<number> {
		this.refuseHeld();
		if (machine === MANAGED || !(await this.managedGrant())) return 404;
		const body = encodeBody(new TextEncoder().encode(goMarshal(settled)));
		return (await this.crossTo(MANAGED, machine, "POST", "/remote/settled", body)).status;
	}

	async webSocketMessage(ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
		if (this.held()) return this.closeHeld();
		const conn = ws.deserializeAttachment() as Conn | null;
		if (!conn) return; // replaced or ended: what it still sends is dropped
		const frame = JSON.parse(typeof message === "string" ? message : new TextDecoder().decode(message)) as Frame;
		if (frame.type === proto.RelayMachineHello) return this.onHello(ws, conn, frame);
		if (frame.type === proto.RelayMachineList) return this.onMachineList(ws, conn, frame);
		// Awaited, so the object stays awake for it; other frames, this
		// socket's too, are delivered meanwhile.
		if (frame.type === proto.RelayMachineRequest) return this.onMachineRequest(ws, conn, frame);
		if (frame.type === proto.RelayPush) {
			// Answered under its own id, never a pending request's (relayserver handlePush).
			this.ctx.waitUntil(handlePush(this.env, frame, { tenant: this.ctx.id.name ?? "", daemonId: conn.daemon, send: (f) => send(ws, f) }));
			return;
		}
		const id = String(frame.request_id);
		const entry = this.pending.get(id);
		// Only the connection a request went to may answer it.
		if (!entry || entry.conn !== conn.id) return; // a pong, or a reply that is not this connection's
		switch (frame.type) {
			case proto.RelayHTTPResponse:
				this.pending.delete(id);
				entry.resolve(frame);
				break;
			case proto.RelayStreamStart:
				entry.resolve(frame);
				break;
			case proto.RelayStreamChunk:
				entry.stream?.enqueue(decodeBody(frame.body as string | undefined));
				break;
			case proto.RelayStreamEnd:
				this.pending.delete(id);
				entry.stream?.close();
				break;
		}
	}

	async webSocketClose(ws: WebSocket, code: number, reason: string): Promise<void> {
		if (!this.held()) this.gone(ws); // held: home's last-seen is not written
		try {
			// Echo the daemon's close. 1005 (no code sent) and the other
			// reserved codes cannot be sent back, so those echo 1000.
			ws.close(sendableClose(code) ? code : 1000, sendableClose(code) ? reason : "");
		} catch {
			// already closed from this side (replaced, or its key ended)
		}
	}

	async webSocketError(ws: WebSocket): Promise<void> {
		if (!this.held()) this.gone(ws);
	}

	// held is the rollback hold (RELAY_HOLD "1", src/index.ts): while the
	// Go relay's state is copied back, nothing here writes D1 or this
	// object's storage. The Worker answers every request 503, but a socket
	// accepted before the hold deploy outlives it (hibernation keeps it), so
	// every wake path checks first: a frame closes every daemon socket 1012,
	// which a daemon redials (every second for a minute, then backing off;
	// relay/client.go reconnectPolicy) into the Worker's 503 until the hold
	// lifts. Nothing else runs.
	private held(): boolean {
		return this.env.RELAY_HOLD === "1";
	}

	// refuseHeld is every RPC's first line: a request on the previous Worker
	// version (during the hold deploy), or an endKey retry already in flight,
	// can still reach a held Tenant. It fails loudly; it writes nothing.
	private refuseHeld(): void {
		if (this.held()) throw new Error("relay held");
	}

	private closeHeld(): void {
		for (const ws of this.ctx.getWebSockets()) {
			try {
				ws.close(CLOSE_RESTART, "relay held");
			} catch {
				// already closing
			}
		}
	}

	// gone is a daemon connection ending, however it ends (relayserver's
	// unregisterConn and leftHome): its work fails and home notes when it left.
	private gone(ws: WebSocket): void {
		const conn = ws.deserializeAttachment() as Conn | null;
		if (!conn) return;
		ws.serializeAttachment(null);
		this.failPending(conn.id);
		this.dropWork(conn.id);
		this.homes.left(conn);
	}

	// dropWork ends a source connection's machine_requests when it goes: the
	// waiting ones are dropped and each running one ends "source disconnected"
	// (relayserver forward), so a machine's late answer finds nothing to
	// answer.
	private dropWork(connId: string): void {
		const work = this.work.get(connId);
		if (!work) return;
		this.work.delete(connId);
		for (const waiting of work.queue) this.budget.release(waiting.held);
		work.queue.length = 0;
		for (const id of work.running.values()) {
			const entry = this.pending.get(id);
			this.pending.delete(id);
			entry?.resolve({ type: SOURCE_GONE });
		}
	}

	// failPending ends every request waiting on a connection.
	private failPending(connId: string): void {
		for (const [id, entry] of this.pending) {
			if (entry.conn !== connId) continue;
			this.pending.delete(id);
			entry.resolve({ type: "daemon_disconnected" });
			entry.stream?.close();
		}
	}
}

// replyBy is a request's answer, or a timeout frame once ms pass, whichever
// comes first: wait registers the resolver an answer arrives through. An
// answer stops the timer. A Promise.race against scheduler.wait would leave
// the losing timer holding the settled answer, body and all, until the
// deadline (#1507).
function replyBy(ms: number, wait: (resolve: (frame: Frame) => void) => void): Promise<Frame> {
	return new Promise<Frame>((resolve) => {
		const timer = setTimeout(() => resolve({ type: "timeout" }), Math.max(0, ms));
		wait((frame) => {
			clearTimeout(timer);
			resolve(frame);
		});
	});
}

// send writes a frame to a daemon's socket, reporting whether it went: a
// socket closing under a replace or a key's end throws, and that is the
// caller's 502, never a 500.
function send(ws: WebSocket, frame: Frame, text = goFrame(frame)): boolean {
	try {
		ws.send(text);
		return true;
	} catch {
		return false;
	}
}

// helloAck tells a machine whether it is home (machine_hello_ack), keys in
// Go's map order.
function helloAck(id: string, home: string): Frame {
	return { home: id === home, home_id: home, id, type: proto.RelayMachineHelloAck };
}

// isStream reports whether a request is one the daemon answers as a stream:
// the event stream (relayserver eventsStream). The Worker has checked who
// may open it. The daemon's pane view is gone (#665), so native never
// streams a pane: such a path is an ordinary buffered tunnel request.
function isStream(method: string, path: string): boolean {
	return (method === "GET" || method === "HEAD") && path === "/events/stream";
}

// requestShapeError refuses an MCP tool's request that could carry more than
// it says: a method outside the five, or a path or query that could end the
// path early, smuggle a query or fragment, or split the request (raw ?, #,
// \\, a control character, or a % that is no %XX escape). Escapes stay
// allowed: Go's tools url.PathEscape their ids into paths.
function requestShapeError(method: string, path: string, query: string): string {
	if (!REQUEST_METHODS.has(method)) return `method ${JSON.stringify(method)} is not one a tool may use`;
	if (!path.startsWith("/") || /[?#\\\x00-\x1f\x7f]|%(?![0-9A-Fa-f]{2})/.test(path)) return "path is not a plain escaped path";
	if (/[#\x00-\x1f\x7f]|%(?![0-9A-Fa-f]{2})/.test(query)) return "query is not a plain encoded query";
	return "";
}

// heldResponse is the Worker's answer while held (src/index.ts).
function heldResponse(): Response {
	return new Response("relay held\n", { status: 503, headers: { "Retry-After": "30" } });
}

// bodyTooLarge is Go's answer to a body past the frame limit.
function bodyTooLarge(): Response {
	return goError(413, `Request body is larger than the tunnel carries (${proto.RelayFrameLimit} bytes)`);
}

// readCapped is a request's body, or null once it passes limit bytes.
async function readCapped(request: Request, limit: number): Promise<Uint8Array | null> {
	if (!request.body) return new Uint8Array();
	const chunks: Uint8Array[] = [];
	let size = 0;
	const reader = request.body.getReader();
	for (;;) {
		const { done, value } = await reader.read();
		if (done) break;
		size += value.length;
		if (size > limit) {
			await reader.cancel();
			return null;
		}
		chunks.push(value);
	}
	const body = new Uint8Array(size);
	let at = 0;
	for (const chunk of chunks) {
		body.set(chunk, at);
		at += chunk.length;
	}
	return body;
}

// tunnelDeadline is how long the tunnel waits (relayserver tunnelDeadline):
// the caller's X-Repowire-Timeout in seconds, capped, else the default.
function tunnelDeadline(raw: string | null, fallback: number): number {
	const text = (raw ?? "").trim();
	if (!text) return fallback;
	const secs = /^[+]?inf(inity)?$/i.test(text) ? Infinity : Number(text); // ParseFloat spells infinity so
	if (Number.isNaN(secs) || secs <= 0) return fallback;
	return secs * 1000 >= TUNNEL_MAX_MS ? TUNNEL_MAX_MS : Math.trunc(secs * 1000);
}

// statusOf is a daemon's status as Go reads it (intValue): a number, else
// 200. One no HTTP response can carry is the daemon's fault: 502.
function statusOf(value: unknown): number {
	const status = typeof value === "number" ? Math.trunc(value) : 200;
	return status >= 200 && status <= 599 ? status : 502;
}

// daemonHeaders are a daemon's response headers as Go copies them
// (copyHeaders): every one but Content-Length, which the relay sets itself.
function daemonHeaders(raw: unknown): Headers {
	const headers = new Headers();
	if (raw && typeof raw === "object") {
		for (const [name, value] of Object.entries(raw)) {
			if (name.toLowerCase() === "content-length") continue;
			try {
				headers.set(name, typeof value === "string" ? value : String(value));
			} catch {
				// a name or value no HTTP header can hold: Go would write it; the runtime cannot
			}
		}
	}
	return headers;
}

// sendableClose reports whether a close code may be sent in a close frame
// (RFC 6455 7.4): 1000-1003, 1007-1014, and 3000-4999.
function sendableClose(code: number): boolean {
	return (code >= 1000 && code <= 1003) || (code >= 1007 && code <= 1014) || (code >= 3000 && code <= 4999);
}
