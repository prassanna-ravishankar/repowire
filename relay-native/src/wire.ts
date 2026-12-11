// How the Go relay writes its answers, so native matches it byte for byte:
// JSON bodies end in a newline (json.Encoder), errors are {"detail"}, and
// times are RFC 3339 with Go's trimmed fraction. Shared by every lane, so the
// relay has one encoder; owned by the integrator.

// RELAY is the X-Repowire-Relay value on every answer but a WebSocket 101,
// so a cutover can tell which relay served a request (stage 1 says
// "cloudflare").
export const RELAY = "native";

// goMarshal is json.Marshal, for frames as well as bodies. Go encodes a map
// with its keys sorted and a struct in field order, so callers build each
// object in the order Go would emit it. Go also escapes <, >, & and
// U+2028/U+2029 inside strings (they appear nowhere else in JSON), and so
// does this.
export function goMarshal(value: unknown): string {
	return JSON.stringify(value).replace(/[<>&\u2028\u2029]/g, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
}

// goJSON is writeJSON: goMarshal and json.Encoder's newline.
export function goJSON(status: number, value: unknown): Response {
	return new Response(goMarshal(value) + "\n", { status, headers: { "Content-Type": "application/json" } });
}

// goError is writeError: {"detail": ...}.
export function goError(status: number, detail: string): Response {
	return goJSON(status, { detail });
}

// rfc3339Nano formats epoch ms as Go's time.RFC3339Nano in UTC: the fraction
// loses its trailing zeros, and the dot too when nothing is left.
export function rfc3339Nano(ms: number): string {
	return new Date(ms).toISOString().replace(/\.?0+Z$/, "Z");
}

// rfc3339 is time.RFC3339 in UTC: whole seconds.
export function rfc3339(ms: number): string {
	return new Date(ms).toISOString().replace(/\.\d+Z$/, "Z");
}
