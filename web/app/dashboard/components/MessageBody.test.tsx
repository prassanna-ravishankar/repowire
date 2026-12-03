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

  it("raw HTML shows as its text, never rendered", () => {
    const el = body();
    expect(el.querySelector("script")).toBeNull();
    expect(el.querySelector("b")).toBeNull();
    expect(el.textContent).toContain("<script>alert(1)</script>");
    expect(el.textContent).toContain("<b>not bold</b>");
  });
});
