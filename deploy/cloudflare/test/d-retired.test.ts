import { afterEach, describe, expect, it, vi } from "vitest";
import worker from "../src/d-retired";


afterEach(() => vi.restoreAllMocks());

describe("the retired /d/ path", () => {
	it("answers 410, the same every time, and logs nothing", async () => {
		const calls: unknown[][] = [];
		for (const level of ["log", "info", "warn", "error", "debug"] as const) {
			vi.spyOn(console, level).mockImplementation((...args: unknown[]) => void calls.push(args));
		}
		const answers = await Promise.all(Array.from({ length: 4 }, () => worker.fetch()));
		const bodies = await Promise.all(answers.map((a) => a.text()));
		expect(answers.map((a) => a.status)).toEqual([410, 410, 410, 410]);
		expect(new Set(bodies).size).toBe(1);
		expect(bodies[0]).toContain("https://relay.repowire.io/dashboard");
		expect(bodies[0]).toContain("repowire advanced relay rotate-key"); // the real command (cli/relay_rotate.go)
		expect(bodies[0]).not.toMatch(/rw_/);
		expect(answers[0].headers.get("X-Repowire-Relay")).toBe("d-retired");
		expect(answers[0].headers.get("Referrer-Policy")).toBe("no-referrer");
		expect(answers[0].headers.get("Cache-Control")).toBe("no-store");
		expect(calls).toEqual([]);
	});

	it("never reads the request: its handler takes none", () => {
		expect(worker.fetch.length).toBe(0);
	});
});
