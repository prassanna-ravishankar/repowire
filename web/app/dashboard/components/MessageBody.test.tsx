import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { MessageBody } from "./MessageBody";

// The GFM sample both clients render the same way.
const SAMPLE = [
  "# Release notes",
  "#### Small heading",
  "**bold**, *italic*, ~~gone~~ and `code`",
  "line one",
  "line two",
  "",
  "- [x] shipped",
  "- [ ] pending",
  "",
  "1. first",
  "2. second",
  "",
  "| col a | col b |",
  "| --- | --- |",
  "| 1 | 2 |",
  "",
  "> quoted",
  "",
  "---",
  "",
  "```",
  "go test ./...",
  "```",
  "",
  "[docs](https://repowire.io/docs) [mail](mailto:a@b.c) [bad](javascript:alert(1)) [ftp](ftp://x.y/z) [chat](irc://irc.example/room) https://bare.example/x",
  "",
  "![diagram](https://img.example/d.png) ![](https://img.example/e.png)",
  "",
  "<script>alert(1)</script> and <b>not bold</b>",
].join("\n");

function body() {
  render(<MessageBody text={SAMPLE} />);
  return screen.getByTestId("message-body");
}

describe("MessageBody: one GFM renderer for every message body", () => {
  it("renders GFM: headings, emphasis, strikethrough, code, lists, task boxes, tables, quotes, rules", () => {
    const el = body();
    expect(el.querySelector("h1")?.textContent).toBe("Release notes");
    expect(el.querySelector("h4")?.textContent).toBe("Small heading");
    expect(el.querySelector("strong")?.textContent).toBe("bold");
    expect(el.querySelector("em")?.textContent).toBe("italic");
    expect(el.querySelector("del")?.textContent).toBe("gone");
    expect(el.querySelector("p code")?.textContent).toBe("code");
    expect(el.querySelector("pre code")?.textContent).toBe("go test ./...\n");
    expect(el.querySelectorAll("ol li")).toHaveLength(2);
    const boxes = [...el.querySelectorAll<HTMLInputElement>("input[type=checkbox]")];
    expect(boxes.map((b) => b.checked)).toEqual([true, false]);
    expect(boxes.every((b) => b.disabled)).toBe(true);
    expect(el.querySelectorAll("table td")).toHaveLength(2);
    expect(el.querySelector("blockquote")?.textContent?.trim()).toBe("quoted");
    expect(el.querySelector("hr")).toBeTruthy();
  });

  it("keeps line breaks as written", () => {
    const el = body();
    const p = [...el.querySelectorAll("p")].find((x) => x.textContent?.includes("line one"))!;
    expect(p.querySelector("br")).toBeTruthy();
  });

  it("opens only http, https and mailto links, in a new tab; others are their text", () => {
    const el = body();
    const links = [...el.querySelectorAll("a")].map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toContainEqual(["docs", "https://repowire.io/docs"]);
    expect(links).toContainEqual(["mail", "mailto:a@b.c"]);
    expect(links).toContainEqual(["https://bare.example/x", "https://bare.example/x"]);
    expect(links.some(([, href]) => /^(javascript|ftp|irc):/.test(href ?? ""))).toBe(false);
    expect(el.textContent).toContain("bad");
    expect(el.textContent).toContain("ftp");
    expect(el.textContent).toContain("chat");
    expect([...el.querySelectorAll("a")].every((a) => a.target === "_blank" && a.rel === "noopener noreferrer")).toBe(true);
  });

  it("an image is a link named by its alt text (or its URL), never loaded", () => {
    const el = body();
    expect(el.querySelector("img")).toBeNull();
    const links = [...el.querySelectorAll("a")].map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toContainEqual(["diagram", "https://img.example/d.png"]);
    expect(links).toContainEqual(["https://img.example/e.png", "https://img.example/e.png"]);
  });

  it("a linked image (a badge) is one link, to the outer destination, named by its alt text", () => {
    render(<MessageBody text="[![build](https://img.example/badge.svg)](https://ci.example/build) and [![](https://img.example/x.png)](https://ci.example/x)" />);
    const el = screen.getByTestId("message-body");
    expect(el.querySelector("a a")).toBeNull();
    expect(el.querySelector("img")).toBeNull();
    const links = [...el.querySelectorAll("a")].map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toEqual([
      ["build", "https://ci.example/build"],
      ["https://img.example/x.png", "https://ci.example/x"],
    ]);
  });

  it("raw HTML shows as its text, never rendered", () => {
    const el = body();
    expect(el.querySelector("script")).toBeNull();
    expect(el.querySelector("b")).toBeNull();
    expect(el.textContent).toContain("<script>alert(1)</script>");
    expect(el.textContent).toContain("<b>not bold</b>");
  });
});

// The sample iOS and web both check (testdata/markdown/gfm-sample.md, from the repo root).
describe("MessageBody on the shared GFM sample", () => {
  const SHARED = readFileSync(resolve(__dirname, "../../../../testdata/markdown/gfm-sample.md"), "utf8");
  function shared() {
    render(<MessageBody text={SHARED} />);
    return screen.getByTestId("message-body");
  }

  it("heading levels 1, 2, 3 and 4", () => {
    const el = shared();
    expect(["h1", "h2", "h3", "h4"].map((h) => el.querySelector(h)?.textContent)).toEqual(["Release status", "What shipped", "Steps", "Small heading"]);
  });

  it("the javascript: link is unlinked but keeps its text; the image is a link; the others open", () => {
    const el = shared();
    const links = [...el.querySelectorAll("a")].map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links.some(([, href]) => href?.startsWith("javascript:"))).toBe(false);
    expect(el.textContent).toContain("a script");
    expect(el.querySelector("img")).toBeNull();
    expect(links).toContainEqual(["relay diagram", "https://example.com/relay.png"]);
    expect(links).toContainEqual(["docs", "https://repowire.io/docs"]);
    // A CommonMark autolink shows its whole URL, scheme included.
    expect(links).toContainEqual(["mailto:team@example.com", "mailto:team@example.com"]);
    expect(links).toContainEqual(["https://example.com/a?b=1", "https://example.com/a?b=1"]);
  });

  it("a single newline is a line break", () => {
    const el = shared();
    const p = [...el.querySelectorAll("p")].find((x) => x.textContent?.includes("A single newline"))!;
    expect(p.querySelector("br")).toBeTruthy();
  });

  it("\"write the notes\" is a bullet nested one level under 2.", () => {
    const el = shared();
    const second = el.querySelectorAll("ol > li")[1];
    expect(second.firstChild?.textContent?.trim()).toBe("Tag the release");
    expect([...second.querySelectorAll(":scope > ul > li")].map((li) => li.textContent)).toEqual(["write the notes", "post them"]);
  });

  it("task boxes: unchecked for review the docs, checked for run the rehearsal", () => {
    const el = shared();
    const box = (text: string) => [...el.querySelectorAll("li")].find((li) => li.textContent?.includes(text))?.querySelector<HTMLInputElement>("input[type=checkbox]");
    expect(box("review the docs")?.checked).toBe(false);
    expect(box("run the rehearsal")?.checked).toBe(true);
  });

  it("the table's alignments are left, center, right", () => {
    const el = shared();
    const heads = [...el.querySelectorAll("th")];
    expect(heads.map((th) => th.textContent)).toEqual(["Machine", "Home", "Version"]);
    expect(heads.map((th) => th.style.textAlign || th.getAttribute("align"))).toEqual(["left", "center", "right"]);
  });

  it("the swift fence and the indented code are code blocks", () => {
    const el = shared();
    const blocks = [...el.querySelectorAll("pre code")];
    expect(blocks.map((c) => c.textContent)).toEqual(["let ok = true\nprint(ok)\n", "indented code block\n"]);
    expect(blocks[0].className).toContain("language-swift");
  });

  it("the <div> shows as text", () => {
    const el = shared();
    expect(el.querySelector("div div, b")).toBeNull();
    expect(el.textContent).toContain("<div>raw <b>html</b> stays as text</div>");
  });
});
