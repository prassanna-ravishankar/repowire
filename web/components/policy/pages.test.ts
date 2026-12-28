import { describe, expect, it } from "vitest";
import { existsSync } from "node:fs";
import { join } from "node:path";
import { POLICY_PAGES, loadPolicy, policyTitle, toSiteLinks } from "./pages";

describe("policy pages", () => {
  it("routes links between policy pages and leaves others alone", () => {
    expect(toSiteLinks("See [privacy](privacy.md), [terms](terms.md#use) and [notes](review-notes.md).")).toBe(
      "See [privacy](/privacy), [terms](/terms#use) and [notes](review-notes.md).",
    );
  });

  it("requires a level-one heading for the title", () => {
    expect(policyTitle("# Repowire support\n\nBody")).toBe("Repowire support");
    expect(() => policyTitle("Body")).toThrow();
  });

  it.each(POLICY_PAGES)("builds %s from its markdown with no local .md links", (page) => {
    const { title, body } = loadPolicy(page);
    expect(title).not.toBe("");
    expect(body).not.toMatch(/draft for review|\[(operator|counsel) |review-notes\.md/i);
    expect(body).toContain("mailto:support@repowire.io");
    expect(body).not.toMatch(/\]\([^)]*\.md[)#]/);
  });

  it("publishes only the three pages", () => {
    expect(POLICY_PAGES).toEqual(["privacy", "terms", "support"]);
    for (const page of POLICY_PAGES) expect(existsSync(join(__dirname, "..", "..", "app", page, "page.tsx"))).toBe(true);
    expect(existsSync(join(__dirname, "..", "..", "app", "review-notes"))).toBe(false);
  });
});
