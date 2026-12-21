// The managed machine's pure rules: the circle rule pinned to proto.SharedCircle,
// ids, framing, and spend admission with its reserve.
import { describe, expect, it } from "vitest";
import { LIMITS, admission } from "../src/managed/limits";
import { framed, idTime, principal, remoteResult, sharedCircle } from "../src/managed/protocol";

describe("sharedCircle (proto.SharedCircle)", () => {
	it("refuses the generated names and accepts the rest", () => {
		for (const reserved of ["", "*", "default", "0", "12", "window-3", "window-0123", "window-123e4567-e89b-12d3-a456-426614174000"]) {
			expect(sharedCircle(reserved), reserved).toBe(false);
		}
		for (const shared of ["managed", "research", "window-", "window-x", "window-123e4567", "1a", "a1", "@human"]) {
			expect(sharedCircle(shared), shared).toBe(true);
		}
	});
});

describe("principal", () => {
	it("needs every part, bounded, in a shared circle or the human's", () => {
		expect(principal({ peer_id: "p", display_name: "n", circle: "research" })).toEqual({ peer_id: "p", display_name: "n", circle: "research" });
		expect(principal({ peer_id: "p", display_name: "n", circle: "@human" })?.circle).toBe("@human");
		expect(principal({ peer_id: "p", display_name: "n", circle: "default" })).toBeNull();
		expect(principal({ peer_id: "", display_name: "n", circle: "research" })).toBeNull();
		expect(principal({ peer_id: "p".repeat(201), display_name: "n", circle: "research" })).toBeNull();
		expect(principal(null)).toBeNull();
		expect(principal("x")).toBeNull();
	});
});

describe("ids and framing", () => {
	it("reads the time an id carries and refuses other shapes", () => {
		expect(idTime("ask", "ask-1700000000-" + "a".repeat(32))).toBe(1700000000);
		expect(idTime("notify", "notif-1700000000-" + "a".repeat(32))).toBe(1700000000);
		expect(idTime("ask", "notif-1700000000-" + "a".repeat(32))).toBeNull();
		expect(idTime("ask", "ask-1700000000-" + "a".repeat(31))).toBeNull();
		expect(idTime("ask", 5)).toBeNull();
	});

	it("frames peer text as an untrusted peer-message with its markup escaped", () => {
		expect(framed("alice@laptop", "ask", "ask-1-x", 'hi <b> & "you"')).toBe(
			'<peer-message from="@alice@laptop" type="ask" correlation-id="ask-1-x">\nhi &lt;b&gt; &amp; &quot;you&quot;\n</peer-message>',
		);
	});

	it("closes an ask in the daemon's vocabulary", () => {
		expect(remoteResult("done", null, "yes")).toEqual(["ack_with_msg", "yes"]);
		expect(remoteResult("done", null, null)).toEqual(["ack", null]);
		expect(remoteResult("unanswered", "aborted", "partial")).toEqual(["aborted", null]);
		expect(remoteResult("unanswered", null, null)).toEqual(["unanswered", null]);
	});
});

describe("admission", () => {
	const none = { ownerDay: 0, ownerMonth: 0, agentDay: 0, ownerHeld: 0, agentHeld: 0, ownerInFlight: 0 };

	it("admits under every cap and names the first cap it would pass", () => {
		expect(admission(none, 0)).toBeNull();
		expect(admission(none, 0.01)).toBeNull();
		expect(admission({ ...none, ownerDay: LIMITS.ownerUsdPerDay }, 0.01)).toMatch(/^budget_exceeded: owner spent or holds \$2\.00 of \$2\.00/);
		expect(admission({ ...none, ownerMonth: LIMITS.ownerUsdPerMonth }, 0.01)).toMatch(/^budget_exceeded: owner this month/);
		expect(admission({ ...none, agentDay: LIMITS.agentUsdPerDay }, 0.01)).toMatch(/^budget_exceeded: agent spent or holds/);
	});

	it("counts the holds of runs in flight and this run's own, so a burst cannot pass a cap", () => {
		// $1.90 spent, $0.05 held: a $0.05 hold fits exactly, $0.06 does not.
		const roomy = { ...LIMITS, runUsdMax: 1 };
		expect(admission({ ...none, ownerDay: 1.9, ownerHeld: 0.05, ownerInFlight: 1 }, 0.05, roomy)).toBeNull();
		expect(admission({ ...none, ownerDay: 1.9, ownerHeld: 0.05, ownerInFlight: 1 }, 0.06, roomy)).toMatch(/^budget_exceeded: owner/);
		expect(admission({ ...none, agentDay: 0.9, agentHeld: 0.05, ownerInFlight: 1 }, 0.05, roomy)).toBeNull();
		expect(admission({ ...none, agentDay: 0.9, agentHeld: 0.05, ownerInFlight: 1 }, 0.06, roomy)).toMatch(/^budget_exceeded: agent/);
	});

	it("caps runs in flight for the owner", () => {
		expect(admission({ ...none, ownerInFlight: LIMITS.runsInFlight - 1 }, 0)).toBeNull();
		expect(admission({ ...none, ownerInFlight: LIMITS.runsInFlight }, 0)).toMatch(/^busy: 4 runs in flight/);
		// The per-run cap is weighed on the hold alone, first, and zero blocks.
		expect(admission(none, LIMITS.runUsdMax)).toBeNull();
		expect(admission(none, LIMITS.runUsdMax + 0.0001)).toBe("run_cap: this run could cost $0.0101; the most allowed a run is $0.0100");
		expect(admission({ ...none, ownerInFlight: LIMITS.runsInFlight }, 0.02)).toMatch(/^run_cap/);
		expect(admission(none, 0, { ...LIMITS, runUsdMax: 0 })).toMatch(/^run_cap/);
		expect(admission(none, 0.008, { ...LIMITS, runUsdMax: 0.0083 })).toBeNull();
	});
});
