// Bodies read with a cap, as Go's http.MaxBytesReader and ParseForm bound
// them: a body past the cap is refused, not read whole.

// readCapped reads a body as text, or null once it passes limit bytes.
export async function readCapped(request: Request, limit: number): Promise<string | null> {
	if (Number(request.headers.get("Content-Length") ?? 0) > limit) return null;
	if (!request.body) return "";
	const chunks: Uint8Array[] = [];
	let size = 0;
	const reader = request.body.getReader();
	for (;;) {
		const { done, value } = await reader.read();
		if (done) break;
		size += value.byteLength;
		if (size > limit) {
			await reader.cancel();
			return null;
		}
		chunks.push(value);
	}
	const bytes = new Uint8Array(size);
	let at = 0;
	for (const chunk of chunks) {
		bytes.set(chunk, at);
		at += chunk.byteLength;
	}
	return new TextDecoder().decode(bytes);
}
