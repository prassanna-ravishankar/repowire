// The provider-backed runtime (src/managed/provider_runtime): one model call
// per run inside hard bounds checked before dispatch, never retried; what the
// provider does not confirm is charged at the run's hold. Through the
// Managed object: the hold is persisted at admission, holds count against
// the budgets while runs are in flight, and an instance that dies mid-run
// charges the hold once on the next start without calling the provider again.
import { runInDurableObject } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import type { Managed } from "../src/managed/object";
import { type Completion, type CompletionRequest, MalformedResponse, type Provider, readCompletion, shapeOf, workersAI } from "../src/managed/provider";
import { BOUNDS, type Bounds, SYSTEM, cost, providerRuntime } from "../src/managed/provider_runtime";
import type { RunInput } from "../src/managed/runtime";
import { owner } from "./daemon";
import { alpha, askId, epochOf, managedOf, on, request, restart, setRuntime, settledPushes, until } from "./managed-helpers";

// A fake provider: answers from a script, counts its calls, and can hang.
// The default price keeps a run's worst case (context plus output cap) under the cost cap.
const CONTEXT = 8192;
function fake(script: (r: CompletionRequest, n: number) => Completion | Promise<Completion>, price = { inputPerM: 0.1, outputPerM: 1, source: "test" }) {
	const calls: CompletionRequest[] = [];
	const provider: Provider = {
		name: "fake",
		model: "fake-1",
		price,
		context: CONTEXT,
		async complete(r) {
			calls.push(r);
			return script(r, calls.length);
		},
	};
	return { provider, calls };
}
const ok = (text: string | null, usage: Completion["usage"] = { input: 100, output: 20 }, finish: Completion["finish"] = "stop"): Completion => ({ text, usage, finish, shape: "test" });
const input = (text: string, agent = "helper"): RunInput => ({ agent, op: "op", text, maxSteps: 1, signal: new AbortController().signal });
const quick: Bounds = { ...BOUNDS, timeoutMs: 50 };
// The hold of a run on a provider: its whole context plus the output cap.
const holdOf = (p: Provider, bounds = BOUNDS) => cost({ input: p.context, output: bounds.maxOutputTokens }, p.price);

describe("the bounded runtime", () => {
	it("makes one call with the system text, the message and the output cap, and charges the reported usage", async () => {
		const { provider, calls } = fake(() => ok("hello"));
		const r = await providerRuntime(provider).run(input("hi there"));
		expect(calls.length).toBe(1);
		expect(calls[0]).toMatchObject({ system: SYSTEM("helper"), user: "hi there", maxOutputTokens: BOUNDS.maxOutputTokens });
		expect(r).toEqual({ status: "done", reason: null, text: "hello", usage: { tokensIn: 100, tokensOut: 20, costUsd: cost({ input: 100, output: 20 }, provider.price), basis: "reported" } });
	});

	it("refuses input past the cap before any call, holding nothing", async () => {
		const { provider, calls } = fake(() => ok("never"));
		const runtime = providerRuntime(provider);
		const long = "x".repeat(BOUNDS.maxInputChars);
		expect(runtime.bound!({ agent: "helper", text: long })).toEqual({ refusal: expect.stringMatching(/^input_too_long: \d+ characters; the limit is 32000$/) });
		expect(await runtime.run(input(long))).toMatchObject({ status: "unanswered", reason: expect.stringMatching(/^input_too_long/), usage: { costUsd: 0 } });
		expect(calls.length).toBe(0);
	});

	it("refuses a model whose worst case passes the cost cap, and holds the worst case otherwise", async () => {
		// Pricey model: the output cap alone costs more than a run may.
		const { provider, calls } = fake(() => ok("never"), { inputPerM: 1, outputPerM: 100, source: "test" });
		const runtime = providerRuntime(provider);
		expect(runtime.bound!({ agent: "helper", text: "hi" })).toEqual({ refusal: expect.stringMatching(/^run_cost_cap: a call could cost \$0\.11\d\d; the cap is \$0\.0100$/) });
		expect(await runtime.run(input("hi"))).toMatchObject({ status: "unanswered", reason: expect.stringMatching(/^run_cost_cap/) });
		expect(calls.length).toBe(0);
		const cheap = fake(() => ok("x"));
		const hold = holdOf(cheap.provider);
		expect(providerRuntime(cheap.provider).bound!({ agent: "helper", text: "hello" })).toEqual({ holdUsd: hold });
		expect(hold).toBeLessThanOrEqual(BOUNDS.maxRunUsd);
		// The configured Workers AI model fits under the cap with its whole context.
		const glm = workersAI({ async run() { return {}; } });
		expect(holdOf(glm)).toBeLessThan(BOUNDS.maxRunUsd);
		expect(providerRuntime(glm).bound!({ agent: "helper", text: "hello" })).toEqual({ holdUsd: holdOf(glm) });
	});

	it("ends a slow call at the timeout, charges the estimate, and never calls again", async () => {
		let settle!: (c: Completion) => void;
		const { provider, calls } = fake(() => new Promise<Completion>((resolve) => (settle = resolve)));
		const r = await providerRuntime(provider, quick).run(input("slow"));
		expect(r.status).toBe("unanswered");
		expect(r.reason).toBe("timeout: no answer in 50 ms (usage estimated)");
		expect(r.usage).toEqual({ basis: "estimated", tokensIn: CONTEXT, tokensOut: BOUNDS.maxOutputTokens, costUsd: holdOf(provider) });
		settle(ok("too late")); // dropped
		await scheduler.wait(10);
		expect(calls.length).toBe(1);
	});

	it("charges the hold for a transport error or an unreadable answer, and keeps the provider's words out of the reason and the log", async () => {
		const logged: string[] = [];
		const error = console.error;
		console.error = (...args: unknown[]) => logged.push(args.map(String).join(" "));
		const thrown = fake(() => { throw new TypeError("socket closed: upstream said sk-secret-123"); });
		let r1;
		try {
			r1 = await providerRuntime(thrown.provider).run(input("x"));
		} finally {
			console.error = error;
		}
		expect(r1).toEqual({ status: "unanswered", reason: "provider_error (usage estimated)", text: null, usage: { basis: "estimated", tokensIn: CONTEXT, tokensOut: BOUNDS.maxOutputTokens, costUsd: holdOf(thrown.provider) } });
		expect(JSON.stringify(r1) + logged.join()).not.toContain("sk-secret");
		expect(logged).toEqual(["managed: provider fake failed for helper/op: TypeError"]);
		const malformed = fake(() => { throw new MalformedResponse("answer has no text", "fields=choices"); });
		const r2 = await providerRuntime(malformed.provider).run(input("x"));
		expect(r2).toMatchObject({ status: "unanswered", reason: "malformed_response: answer has no text (usage estimated)", usage: { basis: "estimated" } });
		expect(r1.usage.costUsd).toBe(r2.usage.costUsd);
		expect(thrown.calls.length + malformed.calls.length).toBe(2);
	});

	it("keeps the whole hold when the answer carries no usage, truncates long answers, and treats an empty one as unanswered", async () => {
		const noUsage = fake(() => ok("short answer", null));
		const r1 = await providerRuntime(noUsage.provider).run(input("q"));
		expect(r1).toEqual({ status: "done", reason: null, text: "short answer", usage: { basis: "estimated", tokensIn: CONTEXT, tokensOut: BOUNDS.maxOutputTokens, costUsd: holdOf(noUsage.provider) } });
		const long = fake(() => ok("y".repeat(BOUNDS.maxOutputChars + 5)));
		const r2 = await providerRuntime(long.provider).run(input("q"));
		expect(r2.text!.length).toBe(BOUNDS.maxOutputChars);
		const empty = fake(() => ok("  \n"));
		expect(await providerRuntime(empty.provider).run(input("q"))).toMatchObject({ status: "unanswered", reason: "no_text: finish stop", usage: { basis: "reported" } });
	});

	it("charges an answer without text at its reported usage, and only an answer without usage at the hold", async () => {
		const logged: string[] = [];
		const error = console.error;
		console.error = (...args: unknown[]) => logged.push(args.map(String).join(" "));
		try {
			// A reasoning pass that spent the cap: usage reported, no text.
			const reasoned = fake(() => ({ text: null, usage: { input: 80, output: 1024 }, finish: "length", shape: "fields=choices,usage choice0=finish_reason,message message=content:null,reasoning_content:string(4000) finish=length usage=prompt_tokens:80,completion_tokens:1024" }));
			const r1 = await providerRuntime(reasoned.provider).run(input("q"));
			expect(r1).toEqual({ status: "unanswered", reason: "no_text: finish length", text: null, usage: { tokensIn: 80, tokensOut: 1024, costUsd: cost({ input: 80, output: 1024 }, reasoned.provider.price), basis: "reported" } });
			expect(r1.usage.costUsd).toBeLessThan(holdOf(reasoned.provider));
			const blank = fake(() => ok(null, null, "other"));
			const r2 = await providerRuntime(blank.provider).run(input("q"));
			expect(r2).toMatchObject({ status: "unanswered", reason: "no_text: finish other (usage estimated)", usage: { basis: "estimated", costUsd: holdOf(blank.provider) } });
			expect(logged.length).toBe(2);
			expect(logged[0]).toContain("reasoning_content:string(4000)");
			expect(reasoned.calls.length + blank.calls.length).toBe(2);
		} finally {
			console.error = error;
		}
	});
});

describe("reading a Workers AI answer", () => {
	it("reads both shapes by field, keeps a text-less answer with usage, and rejects the rest", () => {
		expect(readCompletion({ choices: [{ message: { content: "a" }, finish_reason: "stop" }], usage: { prompt_tokens: 3, completion_tokens: 1 } })).toMatchObject({ text: "a", usage: { input: 3, output: 1 }, finish: "stop" });
		expect(readCompletion({ choices: [{ message: { content: "cut" }, finish_reason: "length" }] })).toMatchObject({ text: "cut", usage: null, finish: "length" });
		expect(readCompletion({ response: "plain", usage: { prompt_tokens: 2, completion_tokens: -1 } })).toMatchObject({ text: "plain", usage: null, finish: "other" });
		// GLM's reasoning pass: no content, reasoning instead, usage reported.
		const reasoned = { choices: [{ message: { role: "assistant", content: null, reasoning_content: "secret thoughts about ping pong" }, finish_reason: "length" }], usage: { prompt_tokens: 80, completion_tokens: 1024, total_tokens: 1104 } };
		const c = readCompletion(reasoned);
		expect(c).toMatchObject({ text: null, usage: { input: 80, output: 1024 }, finish: "length" });
		expect(c.shape).toBe("fields=choices,usage choices=1 choice0=finish_reason,message message=content:null,reasoning_content:string(31),role:string(9) finish=length usage=prompt_tokens:80,completion_tokens:1024,total_tokens:1104");
		expect(c.shape).not.toContain("ping pong");
		for (const bad of [null, "text", 42, {}, { choices: [] }, { choices: [{ message: {} }] }, { response: 7 }]) {
			expect(() => readCompletion(bad)).toThrow(MalformedResponse);
		}
		expect(shapeOf(null)).toBe("type=null");
		expect(shapeOf({ response: 7 })).toBe("fields=response response:number");
		try {
			readCompletion({ choices: [{ message: { content: 5 } }] });
		} catch (e) {
			expect((e as MalformedResponse).shape).toBe("fields=choices choices=1 choice0=message message=content:number");
		}
	});

	it("sends one chat completion through the binding with the output cap and thinking off, and refuses an unpriced model", async () => {
		const runs: unknown[] = [];
		const ai = { async run(model: string, inputs: Record<string, unknown>) { runs.push([model, inputs]); return { response: "pong", usage: { prompt_tokens: 10, completion_tokens: 2 } }; } };
		const p = workersAI(ai);
		expect(p).toMatchObject({ name: "workers-ai", model: "@cf/zai-org/glm-4.7-flash", price: { inputPerM: 0.0605, outputPerM: 0.4 } });
		const c = await p.complete({ system: "S", user: "U", maxOutputTokens: 7, signal: new AbortController().signal });
		expect(c).toMatchObject({ text: "pong", usage: { input: 10, output: 2 }, finish: "other" });
		expect(runs).toEqual([["@cf/zai-org/glm-4.7-flash", { chat_template_kwargs: { enable_thinking: false }, messages: [{ role: "system", content: "S" }, { role: "user", content: "U" }], max_completion_tokens: 7 }]]);
		expect(() => workersAI(ai, "@cf/nobody/unpriced")).toThrow(/no price for Workers AI model/);
	});
});

// holds reads the working runs' holds from the Managed object's storage.
const holds = (o: Awaited<ReturnType<typeof owner>>) =>
	runInDurableObject(managedOf(o), async (m: Managed) => {
		await m.impl();
		return (m as unknown as { ctx: DurableObjectState }).ctx.storage.sql.exec("SELECT agent, hold_usd FROM runs WHERE status = 'working' ORDER BY agent").toArray() as { agent: string; hold_usd: number }[];
	});

describe("through the managed machine", () => {
	it("refuses every run until a provider is configured, charging nothing", async () => {
		const o = await owner();
		const a = await on(o);
		await runInDurableObject(managedOf(o), async (m: Managed) => {
			const impl = await m.impl();
			const { runtimeFor } = await import("../src/managed/impl");
			impl.runtime = runtimeFor({} as never); // the Worker's configuration in this repo: no provider
		});
		const id = askId();
		await request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: await epochOf(a) });
		expect((await request(a, "/remote/asks/" + id, { from: alpha, wait: 5 })).body).toMatchObject({ state: "settled", close_reason: "no_provider: managed has no inference provider configured" });
		expect(await managedOf(o).usage("2000-01-01")).toMatchObject({ runs: 1, cost_usd: 0, estimated_usd: 0 });
	});

	it("persists the hold at admission, counts holds against the agent's budget, and replaces each with the reported cost", async () => {
		const o = await owner();
		const a = await on(o);
		let release!: () => void;
		const gate = new Promise<void>((resolve) => (release = resolve));
		// A hold of about $0.32 a run: three fit under the agent's $1 a day, a fourth does not.
		const { provider, calls } = fake(async () => { await gate; return ok("done", { input: 10, output: 10 }); }, { inputPerM: 1, outputPerM: 300, source: "test" });
		const hold = holdOf(provider);
		expect(hold).toBeGreaterThan(0.3);
		expect(hold).toBeLessThan(0.34);
		await setRuntime(o, providerRuntime(provider, { ...BOUNDS, maxRunUsd: 0.5 }));
		// The platform's run bound and the owner's run cap both make room for it.
		expect((await o.stub.managedBudgetSet({ runUsdMax: 0.5 })).status).toBe(200);
		const epoch = await epochOf(a);
		const ids = [1, 2, 3, 4].map(() => askId());
		const answers = await Promise.all(ids.map((id) => request(a, "/remote/ask", { id, from: alpha, to_peer: "helper", text: "t", expected_epoch: epoch })));
		const open = answers.filter((r) => r.body.state === "open");
		const refused = answers.filter((r) => r.body.state === "settled");
		expect(open.length).toBe(3);
		expect(refused.map((r) => r.body.close_reason)).toEqual([`budget_exceeded: agent spent or holds $${(3 * hold).toFixed(2)} of $1.00; resets 00:00 UTC`]);
		const held = await holds(o);
		expect(held.map((h) => h.hold_usd)).toEqual([hold, hold, hold]);
		expect(calls.length).toBe(3);
		release();
		for (const r of open) expect((await request(a, "/remote/asks/" + r.body.id, { from: alpha, wait: 5 })).body).toMatchObject({ state: "settled", close_reason: "ack_with_msg", reply: "done" });
		expect(await holds(o)).toEqual([]);
		const u = await managedOf(o).usage("2000-01-01");
		expect(u).toMatchObject({ runs: 3, tokens_in: 30, tokens_out: 30, estimated_usd: 0 }); // the refusal is a limit event, not a run
		expect(u.cost_usd).toBeCloseTo(3 * cost({ input: 10, output: 10 }, provider.price), 10);
	});

	it("charges an interrupted run its hold once, as an estimate, and a retry reads that without a second call", async () => {
		const o = await owner();
		const a = await on(o);
		const pushes = settledPushes(a);
		const { provider, calls } = fake(() => new Promise<Completion>(() => {})); // never answers: the instance will die first
		await setRuntime(o, providerRuntime(provider));
		const epoch = await epochOf(a);
		const id = askId();
		const body = { id, from: alpha, to_peer: "helper", text: "what is up", expected_epoch: epoch };
		expect((await request(a, "/remote/ask", body)).body).toMatchObject({ state: "open" });
		const [held] = await holds(o);
		expect(held.hold_usd).toBeGreaterThan(0);
		await restart(o);
		await setRuntime(o, providerRuntime(provider));
		expect((await request(a, "/remote/ask", body)).body).toMatchObject({ state: "settled", close_reason: "interrupted" });
		await until(() => pushes.length === 1);
		expect(await holds(o)).toEqual([]);
		const u = await managedOf(o).usage("2000-01-01");
		expect(u).toMatchObject({ runs: 1, tokens_in: 0, tokens_out: 0 });
		expect(u.cost_usd).toBeCloseTo(held.hold_usd, 12);
		expect(u.estimated_usd).toBeCloseTo(held.hold_usd, 12);
		// Another cold start changes nothing: the run is settled, so recovery has nothing to end.
		await restart(o);
		await setRuntime(o, providerRuntime(provider));
		expect((await request(a, "/remote/asks/" + id, { from: alpha })).body).toMatchObject({ state: "settled", close_reason: "interrupted" });
		expect(await managedOf(o).usage("2000-01-01")).toEqual(u);
		expect(calls.length).toBe(1);
	});

	it("keeps a reported charge and an estimated one apart in the day's totals", async () => {
		const o = await owner();
		const a = await on(o, [{ id: "h1" }, { id: "h2" }]);
		const { provider } = fake((r) => (r.user.includes("fail") ? Promise.reject(new Error("upstream 500")) : ok("fine", { input: 50, output: 5 })));
		await setRuntime(o, providerRuntime(provider));
		const epoch = await epochOf(a);
		const good = askId();
		const bad = askId();
		await request(a, "/remote/ask", { id: good, from: alpha, to_peer: "h1", text: "ok please", expected_epoch: epoch });
		await request(a, "/remote/ask", { id: bad, from: alpha, to_peer: "h2", text: "please fail", expected_epoch: epoch });
		expect((await request(a, "/remote/asks/" + good, { from: alpha, wait: 5 })).body).toMatchObject({ close_reason: "ack_with_msg", reply: "fine" });
		expect((await request(a, "/remote/asks/" + bad, { from: alpha, wait: 5 })).body).toMatchObject({ close_reason: "provider_error (usage estimated)" });
		const u = await managedOf(o).usage("2000-01-01");
		const reported = cost({ input: 50, output: 5 }, provider.price);
		expect(u.runs).toBe(2);
		expect(u.estimated_usd).toBe(holdOf(provider));
		expect(u.cost_usd - u.estimated_usd).toBeCloseTo(reported, 12);
	});
});
