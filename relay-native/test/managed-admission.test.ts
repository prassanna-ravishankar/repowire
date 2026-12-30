// Admission rate and retention for the managed machine (src/managed/rate.ts,
// retention.ts): records grow only as fast as the buckets allow, a refusal
// writes nothing and names its retry, a retried id never spends admission,
// the buckets survive a cold start; and past the cross-machine window the
// settled records, fences, ended runs and charge events go, while anything
// open, the usage rollups and the agents stay.
import { runInDurableObject } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import { RATE } from "../src/managed/limits";
import type { Managed } from "../src/managed/object";
import { Rate } from "../src/managed/rate";
import { REMOTE_WINDOW_S, Retention, SWEEP_INTERVAL_MS } from "../src/managed/retention";
import { echoRuntime } from "../src/managed/runtime";
import { owner } from "./daemon";
import { alpha, askId, epochOf, hanging, managedOf, on, request, restart, setRuntime } from "./managed-helpers";

type Storage = { sql: SqlStorage; kv: DurableObjectStorage["kv"] };
// storageOf runs fn against the managed object's own storage, after the
// object's behaviour is loaded (so recovery has run and the tables exist).
const storageOf = <T>(o: Awaited<ReturnType<typeof owner>>, fn: (s: Storage) => T) =>
	runInDurableObject(managedOf(o), async (m: Managed) => {
		await m.impl();
		const storage = (m as unknown as { ctx: DurableObjectState }).ctx.storage;
		return fn({ sql: storage.sql, kv: storage.kv });
	});
const count = (s: Storage, table: string, where = "1") => Number(s.sql.exec(`SELECT COUNT(*) AS n FROM ${table} WHERE ${where}`).one().n);

describe("the rate buckets", () => {
	it("give a burst, refill at the rate, and say when the next token comes", async () => {
		const o = await owner();
		await storageOf(o, (s) => {
			const rate = new Rate(s.sql);
			const bucket = { burst: 3, everyMs: 1000 };
			for (let i = 0; i < 3; i++) expect(rate.take("b", bucket, 10_000)).toEqual({ ok: true });
			expect(rate.take("b", bucket, 10_000)).toEqual({ ok: false, retryAfterS: 1 });
			expect(rate.take("b", bucket, 10_400)).toEqual({ ok: false, retryAfterS: 1 });
			expect(rate.take("b", bucket, 11_000)).toEqual({ ok: true });
			expect(rate.take("b", bucket, 11_000)).toEqual({ ok: false, retryAfterS: 1 });
			// A long quiet refills to the burst, never past it.
			for (let i = 0; i < 3; i++) expect(rate.take("b", bucket, 100_000)).toEqual({ ok: true });
			expect(rate.take("b", bucket, 100_000)).toEqual({ ok: false, retryAfterS: 1 });
			// A clock that went back spends from what was there.
			expect(rate.take("b", bucket, 90_000)).toEqual({ ok: false, retryAfterS: 1 });
		});
	});

	it("gate a new request by the source's bucket then the tenant's", async () => {
		const o = await owner();
		await storageOf(o, (s) => {
			const rate = new Rate(s.sql);
			const t = 1_000_000;
			for (let i = 0; i < RATE.source.burst; i++) expect(rate.creates("m/peer-a", t)).toEqual({ ok: true });
			expect(rate.creates("m/peer-a", t)).toEqual({ ok: false, retryAfterS: RATE.source.everyMs / 1000 });
			// Another source has its own bucket; the tenant's is shared.
			let admitted = 0;
			for (let i = 0; i < RATE.source.burst; i++) if (rate.creates("m/peer-b", t).ok) admitted++;
			for (let i = 0; i < RATE.source.burst; i++) if (rate.creates("m/peer-c", t).ok) admitted++;
			expect(admitted).toBe(RATE.owner.burst - RATE.source.burst);
			expect(rate.creates("m/peer-d", t)).toEqual({ ok: false, retryAfterS: RATE.owner.everyMs / 1000 });
		});
	});
});

describe("admission at the machine", () => {
	it("refuses the request past a source's burst with 429 and a retry, records nothing, and a retried id spends nothing", async () => {
		const o = await owner();
		const a = await on(o);
		const epoch = await epochOf(a);
		const ids = Array.from({ length: RATE.source.burst }, () => askId());
		for (const id of ids) expect((await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch })).status).toBe(200);
		const over = await request(a, "/remote/ask", { id: askId(), from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch });
		expect(over).toEqual({ status: 429, body: { detail: "rate limited: retry after 6 s; nothing was recorded", error: "rate_limited", retry_after_s: 6 } });
		expect(await storageOf(o, (s) => count(s, "remote_inbound"))).toBe(RATE.source.burst);
		// Retrying a recorded id reads it, whatever the bucket holds.
		for (const id of ids) expect((await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch })).body).toMatchObject({ id });
		expect(await storageOf(o, (s) => count(s, "remote_inbound"))).toBe(RATE.source.burst);
		// The refusal came before any check that writes: no run, no limit event.
		expect(await managedOf(o).usage("2000-01-01")).toMatchObject({ runs: RATE.source.burst });
	});

	it("keeps the buckets across a cold start", async () => {
		const o = await owner();
		const a = await on(o);
		const epoch = await epochOf(a);
		for (let i = 0; i < RATE.source.burst; i++) expect((await request(a, "/remote/ask", { id: askId(), from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch })).status).toBe(200);
		await restart(o);
		await setRuntime(o, echoRuntime);
		expect((await request(a, "/remote/ask", { id: askId(), from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch })).status).toBe(429);
	});

	it("limits the fences a source leaves by reading ids that never arrived, writing none past the burst", async () => {
		const o = await owner();
		const a = await on(o);
		for (let i = 0; i < RATE.fences.burst; i++) expect((await request(a, "/remote/asks/" + askId(), { from: alpha })).body).toMatchObject({ state: "settled", close_reason: "not_delivered" });
		const over = await request(a, "/remote/asks/" + askId(), { from: alpha });
		expect(over).toMatchObject({ status: 429, body: { error: "rate_limited", retry_after_s: 3 } });
		expect(await storageOf(o, (s) => count(s, "remote_fences"))).toBe(RATE.fences.burst);
		// A recorded id still reads, and a fenced one too: neither spends.
		const id = askId();
		await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: await epochOf(a) });
		expect((await request(a, "/remote/asks/" + id, { from: alpha, wait: 5 })).body).toMatchObject({ state: "settled", close_reason: "ack_with_msg" });
	});
});

describe("retention", () => {
	// seed writes rows as they would stand `ageS` seconds ago (tag: hex): an ask, a
	// fence from another id, its run, and for a settled one its charge event
	// (a working run has charged nothing yet).
	const seed = (s: Storage, tag: string, ageS: number, state = "settled") => {
		const createdS = Math.floor(Date.now() / 1000) - ageS;
		const atMs = createdS * 1000;
		const id = `ask-${createdS}-${tag.padEnd(32, "0")}`;
		s.sql.exec("INSERT INTO remote_inbound (id, kind, from_machine, from_peer, from_name, from_circle, to_agent, text, created_at, state, close_reason, settled_at) VALUES (?, 'ask', 'alpha', 'peer-alpha', 'alpha-agent', 'research', 'helper', 't', ?, ?, ?, ?)", id, createdS, state, state === "settled" ? "ack_with_msg" : null, state === "settled" ? atMs : null);
		s.sql.exec("INSERT INTO remote_fences (id, from_machine, from_peer, created_at) VALUES (?, 'alpha', 'peer-alpha', ?)", `ask-${createdS}-${tag.padEnd(31, "0")}f`, createdS);
		s.sql.exec("INSERT INTO runs (agent, op, started_at, settled_at, status, hold_usd) VALUES ('helper', ?, ?, ?, ?, 0.001)", id, atMs, state === "settled" ? atMs : null, state === "settled" ? "done" : "working");
		if (state === "settled") {
			s.sql.exec("INSERT INTO usage_event (id, at, day, agent, kind, cost_usd) VALUES (?, ?, ?, 'helper', 'model', 0.001)", `run:helper:${id}`, atMs, new Date(atMs).toISOString().slice(0, 10));
			s.sql.exec("INSERT INTO usage_day (day, agent, kind, events, cost_usd) VALUES (?, 'helper', 'model', 1, 0.001) ON CONFLICT (day, agent, kind) DO UPDATE SET events = events + 1, cost_usd = cost_usd + 0.001", new Date(atMs).toISOString().slice(0, 10));
		}
		return id;
	};

	it("takes what is past the window and terminal, keeps the rest, and leaves the rollups and agents", async () => {
		const o = await owner();
		await on(o);
		const before = await managedOf(o).usage("2000-01-01");
		const ids = await storageOf(o, (s) => ({
			old: seed(s, "a1", REMOTE_WINDOW_S + 60),
			young: seed(s, "b2", REMOTE_WINDOW_S - 3600),
			oldOpen: seed(s, "c3", REMOTE_WINDOW_S + 60, "open"),
		}));
		const swept = await storageOf(o, (s) => new Retention(s.sql, s.kv).sweep(Date.now()));
		expect(swept).toEqual({ remote_inbound: 1, remote_fences: 2, runs: 1, usage_event: 1 });
		await storageOf(o, (s) => {
			expect(count(s, "remote_inbound", `id = '${ids.old}'`)).toBe(0);
			expect(count(s, "remote_inbound", `id = '${ids.young}'`)).toBe(1);
			expect(count(s, "remote_inbound", `id = '${ids.oldOpen}'`)).toBe(1);
			expect(count(s, "runs", "status = 'working'")).toBe(1);
			expect(count(s, "agents")).toBe(1);
		});
		// The budgets' history is untouched: both settled charges still count.
		const after = await managedOf(o).usage("2000-01-01");
		expect(after.runs).toBe(before.runs + 2);
		expect(after.cost_usd).toBeCloseTo(before.cost_usd + 0.002, 12);
	});

	it("runs on a request when due, at most once an interval, and a read of a swept id is expired", async () => {
		const o = await owner();
		const a = await on(o);
		const old = await storageOf(o, (s) => {
			s.kv.put("managed:swept_at", Date.now()); // swept a moment ago: the next request is too soon
			return seed(s, "d4", REMOTE_WINDOW_S + 60);
		});
		expect((await request(a, "/remote/peers", { from: alpha })).status).toBe(200);
		expect(await storageOf(o, (s) => count(s, "remote_inbound", `id = '${old}'`))).toBe(1);
		await storageOf(o, (s) => s.kv.put("managed:swept_at", Date.now() - SWEEP_INTERVAL_MS));
		expect((await request(a, "/remote/peers", { from: alpha })).status).toBe(200);
		expect(await storageOf(o, (s) => count(s, "remote_inbound", `id = '${old}'`))).toBe(0);
		expect((await request(a, "/remote/asks/" + old, { from: alpha })).body).toEqual({ error: "expired", store_epoch: await epochOf(a) });
		expect(await storageOf(o, (s) => count(s, "remote_fences", `id = '${old}'`))).toBe(0);
	});

	it("never takes a run an earlier instance left working: recovery ends it first, charging its hold once", async () => {
		const o = await owner();
		const a = await on(o);
		const { runtime } = hanging();
		await setRuntime(o, runtime);
		const id = askId();
		await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: await epochOf(a) });
		// Age the working run and its record past the window, as a long sleep would.
		await storageOf(o, (s) => {
			const past = Date.now() - (REMOTE_WINDOW_S + 60) * 1000;
			s.sql.exec("UPDATE runs SET started_at = ? WHERE op = ?", past, id);
			s.sql.exec("UPDATE remote_inbound SET created_at = ? WHERE id = ?", Math.floor(past / 1000), id);
			s.kv.put("managed:swept_at", Date.now() - SWEEP_INTERVAL_MS);
		});
		await restart(o);
		await setRuntime(o, echoRuntime);
		// Recovery ended the run (interrupted, hold charged) on the wake; the
		// next request's sweep took the now-settled, old record and its ended
		// run. A retry is past the create horizon, and the charge stands once.
		expect((await request(a, "/remote/peers", { from: alpha })).status).toBe(200);
		await storageOf(o, (s) => {
			expect(count(s, "runs", `op = '${id}'`)).toBe(0);
			expect(count(s, "remote_inbound", `id = '${id}'`)).toBe(0);
		});
		expect(await managedOf(o).usage("2000-01-01")).toMatchObject({ runs: 1, estimated_usd: 0 });
	});
});
