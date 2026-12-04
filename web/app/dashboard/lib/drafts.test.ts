import { afterEach, describe, expect, it } from "vitest";
import {
  __resetDraftsForTests,
  clearDraft,
  getDraftFiles,
  getDraftText,
  setDraftFiles,
  setDraftText,
} from "./drafts";
import { __resetProtectionForTests, isProtected } from "./protection";

afterEach(() => {
  __resetDraftsForTests();
  __resetProtectionForTests();
});

describe("drafts store", () => {
  it("starts empty per peer", () => {
    expect(getDraftText("p1")).toBe("");
    expect(getDraftFiles("p1")).toEqual([]);
    expect(isProtected("p1")).toBe(false);
  });

  it("synchronously marks protection on dirty text", () => {
    setDraftText("p1", "hi");
    expect(getDraftText("p1")).toBe("hi");
    expect(isProtected("p1")).toBe(true);
  });

  it("synchronously clears protection on empty / whitespace text", () => {
    setDraftText("p1", "hello");
    expect(isProtected("p1")).toBe(true);
    setDraftText("p1", "   ");
    expect(isProtected("p1")).toBe(false);
    setDraftText("p1", "");
    expect(isProtected("p1")).toBe(false);
  });

  it("treats an attachment as dirty", () => {
    const f = new File(["x"], "x.txt", { type: "text/plain" });
    setDraftFiles("p1", [f]);
    expect(isProtected("p1")).toBe(true);
    setDraftFiles("p1", []);
    expect(isProtected("p1")).toBe(false);
  });

  it("keeps drafts isolated per peer", () => {
    setDraftText("p1", "alice draft");
    setDraftText("p2", "bob draft");
    expect(getDraftText("p1")).toBe("alice draft");
    expect(getDraftText("p2")).toBe("bob draft");
    expect(isProtected("p1")).toBe(true);
    expect(isProtected("p2")).toBe(true);
  });

  it("clearDraft wipes both fields and releases protection", () => {
    const f = new File(["x"], "x.txt");
    setDraftText("p1", "x");
    setDraftFiles("p1", [f]);
    expect(isProtected("p1")).toBe(true);
    clearDraft("p1");
    expect(getDraftText("p1")).toBe("");
    expect(getDraftFiles("p1")).toEqual([]);
    expect(isProtected("p1")).toBe(false);
  });
});

describe("ordered attachment drafts", () => {
  it("keeps stable empty snapshots and File identities through append/remove and peer switches", () => {
    expect(getDraftFiles("empty")).toBe(getDraftFiles("empty"));
    const a = new File(["a"], "same.txt");
    const b = new File(["b"], "same.txt");
    setDraftFiles("p1", [a]);
    setDraftFiles("p2", [b]);
    setDraftFiles("p1", [...getDraftFiles("p1"), b]);
    expect(getDraftFiles("p1")[0]).toBe(a);
    expect(getDraftFiles("p1")[1]).toBe(b);
    setDraftFiles("p1", getDraftFiles("p1").filter((_, i) => i !== 0));
    expect(getDraftFiles("p1")[0]).toBe(b);
    expect(isProtected("p1")).toBe(true);
    setDraftFiles("p1", []);
    expect(isProtected("p1")).toBe(false);
    expect(getDraftFiles("p2")[0]).toBe(b);
  });
});
