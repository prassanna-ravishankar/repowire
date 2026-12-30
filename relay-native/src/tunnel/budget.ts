// The Tenant's budget for the bodies of requests in flight: one per object,
// shared by the HTTP tunnel and cross-machine requests, because both live in
// the one isolate's memory and a few large bodies past it reset the object
// and drop every socket in it (#1269, #1507).
//
// A request holds its body's size from admission until its answer has been
// handed on. Until it is sent that is the body itself (a cross-machine
// request waiting its turn keeps its body in the queue). Once sent, the
// object keeps no copy of it, and the hold stands for the answer on its way
// back. Copies made and dropped within one turn (the raw message, the parsed
// frame, an answer re-encoded for its source) are not held: nothing else
// runs in that turn, so no admission can be refused for them.
//
// BODY_BUDGET is 32 MiB, from the native shadow (#1507): with nothing held
// across a wait, bursts of 10 MiB crossings both ways still reset the
// isolate (128 MB) at four at once, 7 rounds in 10, because each large frame
// briefly exists as the raw message, the parsed body, the re-encoded frame
// and its send buffer. Two at once never did. 32 MiB admits two 10 MiB
// bodies (13.3 MiB each, base64) and refuses a third 429, which callers
// retry, while small requests keep flowing. It is admission control for a
// fixed isolate, not a tuning knob: carrying more large bodies at once needs
// them out of the frame (chunked, or out of band), not a larger budget. The
// conformance sections "budget edge" and "crossing memory" prove it only
// where they pass against a deployed relay: wrangler dev does not enforce
// the isolate limit.
export const BODY_BUDGET = 32 << 20;

export class Budget {
	private held = 0;

	constructor(readonly limit: number = BODY_BUDGET) {}

	// reserve takes bytes if they fit, and says whether they did. A request
	// larger than the whole budget never fits.
	reserve(bytes: number): boolean {
		if (this.held + bytes > this.limit) return false;
		this.held += bytes;
		return true;
	}

	release(bytes: number): void {
		this.held = Math.max(0, this.held - bytes);
	}

	get inUse(): number {
		return this.held;
	}
}
