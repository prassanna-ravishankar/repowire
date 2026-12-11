// Go's url.ParseQuery and Values.Encode, for the one query the relay
// rewrites: a request's, once ?machine= leaves it (relayserver
// requestTarget). Strings here hold bytes, one per char (a URL's query is
// ASCII), so ordering and escaping are Go's byte-wise ones.

// Query is url.Values: each key's values in order, keys in arrival order.
export type Query = Map<string, string[]>;

// parseQuery is url.ParseQuery with its error dropped, as r.URL.Query()
// does: a pair holding ";" or a bad escape is skipped, an empty one too.
export function parseQuery(raw: string): Query {
	const query: Query = new Map();
	for (const pair of raw.split("&")) {
		if (pair === "" || pair.includes(";")) continue;
		const at = pair.indexOf("=");
		const key = unescape(at < 0 ? pair : pair.slice(0, at));
		const value = unescape(at < 0 ? "" : pair.slice(at + 1));
		if (key === null || value === null) continue;
		const values = query.get(key);
		if (values) values.push(value);
		else query.set(key, [value]);
	}
	return query;
}

// encodeQuery is Values.Encode: keys sorted, each value in order,
// QueryEscape'd.
export function encodeQuery(query: Query): string {
	return [...query.keys()]
		.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
		.flatMap((key) => query.get(key)!.map((value) => `${escape(key)}=${escape(value)}`))
		.join("&");
}

// unescape is QueryUnescape: "+" is a space, and "%" must start two hex
// digits, or the whole component is refused (null).
function unescape(s: string): string | null {
	let out = "";
	for (let i = 0; i < s.length; i++) {
		const c = s[i];
		if (c === "+") {
			out += " ";
		} else if (c === "%") {
			const hex = s.slice(i + 1, i + 3);
			if (!/^[0-9a-fA-F]{2}$/.test(hex)) return null;
			out += String.fromCharCode(parseInt(hex, 16));
			i += 2;
		} else {
			out += c;
		}
	}
	return out;
}

// escape is QueryEscape: letters, digits and -_.~ stay, a space is "+",
// every other byte is %XX in upper case.
function escape(s: string): string {
	let out = "";
	for (const c of s) {
		if (/[A-Za-z0-9\-_.~]/.test(c)) out += c;
		else if (c === " ") out += "+";
		else out += "%" + c.charCodeAt(0).toString(16).toUpperCase().padStart(2, "0");
	}
	return out;
}
