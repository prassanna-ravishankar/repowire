// The relay-wide ceiling's log line (#1393's alert reads it): once a minute
// per limit, the limit's name only, and only for the ceiling's refusals.
import { env } from "cloudflare:workers";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Env } from "../src/env";
import { CEILING_LOG_MS, type Limit, allowFor, resetCeilingLog } from "../src/limiter";

afterEach(() => {
	vi.restoreAllMocks();
	resetCeilingLog();
});

// A limit of its own per test: one token relay-wide, refilled after an hour.
const limit = (): Limit => ({ name: `ceiling-${crypto.randomUUID()}`, client: { everyMs: 3_600_000, burst: 1 }, global: { everyMs: 3_600_000, burst: 1 } });

describe("the relay-wide ceiling", () => {
	it("logs its limit's name once a minute while it refuses, never the client", async () => {
		const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
		const l = limit();
		const e = env as Env;
		expect(await allowFor(e, "client:198.51.100.1", l)).toBe(true);
		expect(await allowFor(e, "client:198.51.100.1", l)).toBe(false); // its own bucket: no line
		expect(warn).not.toHaveBeenCalled();

		expect(await allowFor(e, "client:198.51.100.2", l)).toBe(false); // the ceiling
		expect(await allowFor(e, "client:198.51.100.3", l)).toBe(false); // the ceiling again, inside the minute
		expect(warn.mock.calls).toEqual([[`limit ${l.name}: relay-wide ceiling reached`]]);

		const now = Date.now();
		vi.spyOn(Date, "now").mockReturnValue(now + CEILING_LOG_MS);
		expect(await allowFor(e, "client:198.51.100.4", l)).toBe(false);
		expect(warn).toHaveBeenCalledTimes(2);
		expect(JSON.stringify(warn.mock.calls)).not.toContain("198.51.100");
	});

	it("throttles each limit on its own", async () => {
		const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
		const [a, b] = [limit(), limit()];
		for (const l of [a, b]) {
			await allowFor(env as Env, "client:198.51.100.1", l);
			await allowFor(env as Env, "client:198.51.100.2", l);
		}
		expect(warn.mock.calls.map(([line]) => line)).toEqual([`limit ${a.name}: relay-wide ceiling reached`, `limit ${b.name}: relay-wide ceiling reached`]);
	});
});
