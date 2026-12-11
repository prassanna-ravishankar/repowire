// The Tenant's budget for the bodies it holds while a request waits on a
// daemon: one per object, shared by the HTTP tunnel and cross-machine
// requests, because both live in the one isolate's memory and a few large
// bodies past it reset the object and drop every socket in it.
//
// What is counted is each waiting request's frame (its body, base64, in
// JSON), the copy the object keeps until the answer comes. BODY_BUDGET is
// set from G1: four 10 MiB uploads at once (about 53 MiB of frames, beside
// four 10 MiB downloads) ran without a reset, so 64 MiB admits those and
// refuses a fifth large one with 429, which a caller retries.
//
// Headroom: each waiting frame also exists briefly as the raw message and
// the parsed frame while it is handled. The conformance section "budget
// edge" fills 62.7 MiB with tunnel and cross-machine frames at once and
// checks the object does not reset. It passes under wrangler dev, which does
// not enforce the 128 MB isolate limit, so the edge is proven only where
// that section passes against a deployed relay (the native shadow); lower
// this if it fails there.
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
