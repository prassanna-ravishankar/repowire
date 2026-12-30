// The pilot is one existing relay account. Never derive it from a request,
// a peer's display name, a circle, or the machine being dialled.
export function pilotOwner(configured: string | undefined, tenant: string | undefined): boolean {
	return !!configured && /^token-[a-f0-9]{64}$/.test(configured) && tenant === configured;
}
