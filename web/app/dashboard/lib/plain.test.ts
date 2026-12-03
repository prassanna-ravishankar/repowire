import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { plainPreview } from "./plain";

describe("plainPreview", () => {
  it("drops the markers and keeps the words", () => {
    expect(plainPreview("Some **bold**, *italic*, __under__, _it_, ~~gone~~ and `code`.")).toBe("Some bold, italic, under, it, gone and code.");
    expect(plainPreview("## Status\n> quoted\n- one\n1. two\n- [x] done\n- [ ] todo")).toBe("Status quoted one two done todo");
    expect(plainPreview("[docs](https://repowire.io/docs) and ![diagram](https://x.y/d.png) and <mailto:a@b.c>")).toBe("docs and diagram and mailto:a@b.c");
    expect(plainPreview("```go\ngo test ./...\n```")).toBe("go test ./...");
    expect(plainPreview("| a | b |\n|:--|--:|\n| 1 | 2 |")).toBe("a b 1 2");
    expect(plainPreview("before\n\n---\n\nafter")).toBe("before after");
  });

  it("code keeps every character: pipes, operators, globs", () => {
    expect(plainPreview("Run `cat log | grep error` then `a || b` on `src/**/*.ts`")).toBe("Run cat log | grep error then a || b on src/**/*.ts");
    expect(plainPreview("```sh\nls *.md | wc -l\n```")).toBe("ls *.md | wc -l");
    expect(plainPreview("raw <b>html</b> stays")).toBe("raw <b>html</b> stays");
  });

  it("an image reads as MessageBody shows it: its alt text, else its URL; reference images too", () => {
    expect(plainPreview("![](https://example.com/image.png)")).toBe("https://example.com/image.png");
    expect(plainPreview("![screenshot][shot]\n\n[shot]: https://example.com/s.png")).toBe("screenshot");
    expect(plainPreview("![][shot]\n\n[shot]: https://example.com/s.png")).toBe("https://example.com/s.png");
  });

  it("leaves plain text as it is, arithmetic and snake_case included", () => {
    expect(plainPreview("2 * 3 * 4 = 24, see peer_id and file_name")).toBe("2 * 3 * 4 = 24, see peer_id and file_name");
    expect(plainPreview("  one\n\n two  ")).toBe("one two");
  });

  it("cuts at max with an ellipsis, after the markers are gone", () => {
    expect(plainPreview("**abcdef**", 4)).toBe("abc…");
    expect(plainPreview("**abc**", 3)).toBe("abc");
  });

  it("the shared GFM sample reads as plain words", () => {
    const sample = readFileSync(resolve(__dirname, "../../../../testdata/markdown/gfm-sample.md"), "utf8");
    const plain = plainPreview(sample);
    expect(plain.startsWith("Release status What shipped Some bold, some italic, some inline code, and struck text.")).toBe(true);
    expect(plain).not.toMatch(/\*\*|~~|```|^#|\]\(/);
  });
});
