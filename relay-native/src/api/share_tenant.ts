// Lane B's side of the share seam with lane A's Tenant (agreed for A3):
// hasTarget(machine) is Go's target() != nil, daemons() its anyDaemon, and a
// share reaches its owner's daemon only through shareStream and shareAsk,
// which build fixed requests (no client path, query or headers), take no key
// hash and track no key use. ssePeerFilter and the ask JSON stay here.
import type { Env } from "../env";
import type { Share } from "./shares";

interface ShareSeam {
	hasTarget(machine: string): Promise<boolean>;
	daemons(): Promise<unknown[]>;
	shareStream(shareId: string, machine: string): Promise<Response>;
	shareAsk(shareId: string, machine: string, body: string): Promise<Response>;
}

function tenant(env: Env, id: string): ShareSeam {
	return env.TENANT.getByName(id) as unknown as ShareSeam;
}

// shareTarget is whether a share's request has a daemon to go to: the named
// machine, or the owner's home (else any daemon) for a share with none.
export function shareTarget(env: Env, owner: string, machine: string): Promise<boolean> {
	return tenant(env, owner).hasTarget(machine);
}

// anyDaemon is whether the owner has a daemon connected at all.
export async function anyDaemon(env: Env, owner: string): Promise<boolean> {
	return (await tenant(env, owner).daemons()).length > 0;
}

// shareStream is the owner's daemon's raw /events/stream, for share s; the
// caller filters it to the shared peer.
export function shareStream(env: Env, s: Share): Promise<Response> {
	return tenant(env, s.user_id).shareStream(s.share_id, s.machine);
}

// shareAsk posts body, the ask the Worker built, to the owner's daemon.
export function shareAsk(env: Env, s: Share, body: string): Promise<Response> {
	return tenant(env, s.user_id).shareAsk(s.share_id, s.machine, body);
}
