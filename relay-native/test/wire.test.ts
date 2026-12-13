// The Go wire shape (src/wire.ts), against bytes Go's encoding/json wrote.
import { describe, expect, it } from "vitest";
import { goMarshal } from "../src/wire";

describe("goMarshal", () => {
	it("writes a lone surrogate as U+FFFD, in keys and values, as Go does", () => {
		// Go: json.Unmarshal of this input, then json.Marshal, gives these bytes.
		const input = '{"s":"a\\ud800b\\udfffc\\ud83d\\ude00d\\\\ud800","\\udc00k":1}';
		expect(goMarshal(JSON.parse(input))).toBe('{"s":"a�b�c\u{1f600}d\\\\ud800","�k":1}');
	});

	it("leaves well-formed text, pairs and an escaped backslash as they are", () => {
		const ls = String.fromCharCode(0x2028); // a literal one breaks the test's transform
		expect(goMarshal({ s: `\u{1f600} <a&b> ${ls} \\ud800` })).toBe('{"s":"\u{1f600} \\u003ca\\u0026b\\u003e \\u2028 \\\\ud800"}');
		expect(goMarshal(["x", 1, null])).toBe('["x",1,null]');
	});
});
