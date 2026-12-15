// Lane B's request and response helpers, as the Go relay reads and answers.
// JSON is written through ../wire (goJSON, goError); Go encodes a map with
// its keys sorted, so maps here list theirs sorted.

import { readCapped } from "../body";

// readJSON is decodeJSON: the body as JSON (at most 16 MiB), or undefined
// when it is not JSON. An empty body is undefined too, as io.EOF is in Go.
export async function readJSON(request: Request): Promise<unknown> {
	const text = await readCapped(request, 16 << 20);
	if (text === null) return undefined;
	try {
		return JSON.parse(text);
	} catch {
		return undefined;
	}
}

// isObject is a JSON value Go decodes into a struct: an object, or null.
export function isObject(value: unknown): value is Record<string, unknown> | null {
	return value === null || (typeof value === "object" && !Array.isArray(value));
}

// sorted lists an object's keys in order, as Go encodes a map.
export function sorted(value: Record<string, unknown>): Record<string, unknown> {
	return Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
}

// methodNotAllowed is Go's ServeMux answer to a known path with another method.
export function methodNotAllowed(allow: string): Response {
	return new Response("Method Not Allowed\n", { status: 405, headers: { Allow: allow, "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" } });
}

// pathSegment is the decoded nth segment of the path (Go's PathValue), or
// null when it does not decode.
export function pathSegment(url: URL, n: number): string | null {
	try {
		return decodeURIComponent(url.pathname.split("/")[n] ?? "");
	} catch {
		return null;
	}
}

// escapeHTML is Go's html.EscapeString.
export function escapeHTML(s: string): string {
	return s.replace(/[<>&'"]/g, (c) => ({ "<": "&lt;", ">": "&gt;", "&": "&amp;", "'": "&#39;", '"': "&#34;" })[c] as string);
}
