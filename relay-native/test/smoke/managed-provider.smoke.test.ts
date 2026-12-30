// A controlled smoke of the provider-backed runtime against the real
// Workers AI binding: one bounded call, paid by the account of the wrangler
// login on this machine. Skipped unless MANAGED_SMOKE=1. The most it can
// cost is the run's hold (printed before the call); the runtime makes one
// call and never retries. Run:
//   MANAGED_SMOKE=1 npx vitest run --config vitest.smoke.config.mts
import { getPlatformProxy } from "wrangler";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { type AiBinding, DEFAULT_WORKERS_AI_MODEL, workersAI } from "../../src/managed/provider";
import { BOUNDS, cost, providerRuntime } from "../../src/managed/provider_runtime";

const enabled = process.env.MANAGED_SMOKE === "1";

describe.skipIf(!enabled)("Workers AI through the bounded runtime", () => {
	let platform: Awaited<ReturnType<typeof getPlatformProxy<{ AI: AiBinding }>>>;
	beforeAll(async () => {
		platform = await getPlatformProxy<{ AI: AiBinding }>({ configPath: "wrangler.smoke.jsonc", persist: false });
	});
	afterAll(async () => {
		await platform?.dispose();
	});

	it("answers one peer message once, within the hold", async () => {
		// The runtime logs an answer's sanitized shape (field names and types,
		// finish reason, token counts) when it has no text; the smoke shows it.
		const diagnostics: string[] = [];
		const error = console.error;
		console.error = (...args: unknown[]) => { diagnostics.push(args.map(String).join(" ")); error(...args); };
		const provider = workersAI(platform.env.AI, process.env.MANAGED_MODEL || DEFAULT_WORKERS_AI_MODEL);
		const hold = cost({ input: provider.context, output: BOUNDS.maxOutputTokens }, provider.price);
		console.log(`model ${provider.model}; the most this run can cost: $${hold.toFixed(4)}`);
		expect(hold).toBeLessThanOrEqual(BOUNDS.maxRunUsd);
		const runtime = providerRuntime(provider);
		const result = await runtime.run({
			agent: "smoke",
			op: "smoke-1",
			text: '<peer-message from="@alpha" type="ask" correlation-id="ask-1">What is the second word of "ping pong"?</peer-message>',
			maxSteps: 1,
			signal: new AbortController().signal,
		}).finally(() => { console.error = error; });
		console.log(JSON.stringify({ status: result.status, reason: result.reason, usage: result.usage, textLength: result.text?.length ?? 0, diagnostics }));
		expect(result.status).toBe("done");
		expect(result.text?.toLowerCase()).toContain("pong");
		expect(result.usage.basis).toBe("reported");
		expect(result.usage.costUsd).toBeLessThanOrEqual(hold);
	});
});
