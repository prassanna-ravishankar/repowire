import { env } from "cloudflare:workers";
import { expect, it } from "vitest";
import worker from "../src/index";
import type { Env } from "../src/env";

function check(token?: string, method = "GET", hold = "0") {
	const request = new Request("https://relay.example/.well-known/openai-apps-challenge", { method });
	return worker.fetch(request, { ...env, OPENAI_APPS_CHALLENGE: token, RELAY_HOLD: hold } as Env);
}

it("returns only one configured public domain challenge as plain text", async () => {
	const res = await check("fixture-proof-1");
	expect(res.status).toBe(200);
	expect(res.headers.get("content-type")).toContain("text/plain");
	expect(res.headers.get("cache-control")).toBe("no-store");
	expect(await res.text()).toBe("fixture-proof-1");
});

it("never publishes missing or combined proofs and respects the relay hold", async () => {
	for (const token of [undefined, "", "a\nb", "a b"]) {
		expect((await check(token)).status).toBe(404);
	}
	expect((await check("fixture", "POST")).ok).toBe(false);
	expect((await check("fixture", "GET", "1")).status).toBe(503);
});
