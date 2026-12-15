// /d/{token}/{path...}, old clients' key-in-path tunnel, is retired: it is
// Go's 404 here, whoever asks, and never reaches a daemon. relay.repowire.io
// routes /d/* to repowire-relay-d-retired (deploy/cloudflare) instead.
import { env } from "cloudflare:workers";
import { describe, expect, it } from "vitest";
import type { Env } from "../src/env";
import worker from "../src/index";
import * as proto from "../src/proto.gen";
import { dial, owner } from "./daemon";

const front = (path: string, init: RequestInit = {}) => worker.fetch(new Request("https://relay.test" + path, init), env as unknown as Env);

describe("the retired /d/ path", () => {
	it("is 404 for a good key, a bad one, a cookie and an upgrade, and the daemon hears nothing", async () => {
		const o = await owner();
		const desk = await dial(o, "desk", "i1");
		const before = desk.frames.length;
		const answers = [
			await front(`/d/${o.key}/peers`),
			await front(`/d/${o.key}/peers?x=1`, { method: "POST", body: "hi" }),
			await front("/d/rw_short/peers"),
			// A signed-in browser: the cookie tunnel would carry the path, key and all.
			await front(`/d/${o.key}/peers`, { headers: { Cookie: `rw_token=${o.key}` } }),
			await front(`/d/${o.key}/ws/relay?daemon_id=desk`, { headers: { Upgrade: "websocket", Connection: "Upgrade" } }),
		];
		expect(answers.map((a) => a.status)).toEqual([404, 404, 404, 404, 404]);
		expect(await answers[0].text()).toBe("404 page not found\n");
		await new Promise((r) => setTimeout(r, 50));
		expect(desk.frames.slice(before).some((f) => f.type === proto.RelayHTTPRequest || f.type === proto.RelayStreamRequest)).toBe(false);
		expect((await o.stub.daemons()).map((d) => d.daemon_id)).toEqual(["desk"]);
	});
});
