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
// Before #1507 each request held its frame while it waited, but every
// suspended handler also kept the raw message and the parsed body, so four
// 10 MiB crossings both ways could pass the 128 MB isolate limit under a
// budget that read 53 MiB. BODY_BUDGET is from G1: four 10 MiB uploads at
// once (about 53 MiB of frames, beside four 10 MiB downloads) ran without a
// reset, so 64 MiB admits those and refuses a fifth large one with 429,
// which a caller retries. The conformance sections "budget edge" and
// "cross-machine" (4 and 5 concurrent 10 MiB crossings) prove it only where
// they pass against a deployed relay (the native shadow): wrangler dev does
// not enforce the isolate limit.
export const BODY_BUDGET = 64 << 20;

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
