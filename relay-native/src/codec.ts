// Tunnel bodies travel base64 in JSON frames. G1 found that decoding through
// a binary string keeps enough copies of a 10 MiB body to reset a Tenant
// object when two transfers overlap; the runtime's own base64 keeps one copy.
// Rule: bodies go through these two functions only.

const U8 = Uint8Array as unknown as { fromBase64(s: string): Uint8Array };

export function decodeBody(b64: string | undefined): Uint8Array {
	return b64 ? U8.fromBase64(b64) : new Uint8Array();
}

export function encodeBody(bytes: Uint8Array): string {
	return (bytes as unknown as { toBase64(): string }).toBase64();
}
