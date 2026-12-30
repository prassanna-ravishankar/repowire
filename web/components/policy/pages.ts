// The policy pages' one source: plugins/openai/policies, read at build time.
// Other files there (review notes) are never published.
import { readFileSync } from "node:fs";
import { join } from "node:path";

export const POLICY_PAGES = ["privacy", "terms", "support"] as const;
export type PolicyPage = (typeof POLICY_PAGES)[number];

const SOURCE = join(process.cwd(), "..", "plugins", "openai", "policies");

// toSiteLinks turns a link to a sibling page's markdown into its route.
export function toSiteLinks(body: string): string {
  const pages = POLICY_PAGES.join("|");
  return body.replace(new RegExp(`\\]\\((${pages})\\.md(#[^)]*)?\\)`, "g"), (_, page: string, hash = "") => `](/${page}${hash})`);
}

export function policyTitle(body: string): string {
  const first = body.split("\n", 1)[0];
  if (!first.startsWith("# ")) throw new Error("A policy page must start with a level-one heading");
  return first.slice(2).trim();
}

export function loadPolicy(page: PolicyPage): { title: string; body: string } {
  const body = toSiteLinks(readFileSync(join(SOURCE, `${page}.md`), "utf8"));
  return { title: policyTitle(body), body };
}
