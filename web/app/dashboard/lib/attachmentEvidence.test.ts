import { describe, expect, it } from "vitest";
import { attachmentEvidence, attachmentPage, attachmentProjection, attachmentRows, mergeAttachmentProjection } from "./attachmentEvidence";
import type { ConvItem, ConversationPage } from "./conversation";
const capability = { version: 1, scope: "loaded_direct_items", status: "complete" } as const;
const ref = { slot: 0, filename: "report.pdf", attachment_id: "id", metadata_limited: false, storage_origin: { state: "verified", path: "/private" } };
const item = { id: "i", source: "inbox", peer: "p", from: { name: "human" }, attachment_evidence: { status: "complete", references: [ref] } } as unknown as ConvItem;
describe("attachment evidence", () => {
  it("distinguishes unsupported, known empty, and malformed evidence without losing messages", () => {
    expect(attachmentProjection({ ...capability, version: 2 })).toBeUndefined();
    expect(attachmentEvidence({ status: "complete", references: [] })).toEqual({ status: "complete", references: [] });
    const page = attachmentPage({ items: [{ ...item, attachment_evidence: true }], attachment_projection: capability } as unknown as ConversationPage);
    expect(page.items[0].id).toBe("i"); expect(page.items[0].attachment_evidence?.status).toBe("unavailable");
    expect(attachmentPage({ items: [item] } as ConversationPage).items[0].attachment_evidence).toBeUndefined();
  });
  it("never repairs identity or enables copied origins and preserves source slot", () => {
    const e = attachmentEvidence({ status: "complete", references: [{ ...ref, slot: 2, attachment_id: "a".repeat(129), size: true }] });
    expect(e.status).toBe("limited"); expect(e.references[0]).toMatchObject({ slot: 2, attachment_id: undefined, size: undefined, storage_origin: { state: "unknown" } });
    expect(JSON.stringify(e)).not.toContain("/private");
    for (const size of [-1, 1.5, Infinity, Number.MAX_SAFE_INTEGER + 1, "3"]) expect(attachmentEvidence({ status: "complete", references: [{ ...ref, size }] }).status).toBe("limited");
  });
  it("keeps occurrences and account/machine scopes separate, replacing snapshots rather than fusing slots", () => {
    const clean = attachmentPage({ items: [item], attachment_projection: capability } as ConversationPage).items[0];
    const remote = { ...clean, remote: { machine: "other", peer_id: "p" } };
    const rows = attachmentRows("account1", [clean, remote]); expect(rows).toHaveLength(2); expect(rows[0].key).not.toBe(rows[1].key);
    expect(attachmentRows("account2", [clean])[0].key).not.toBe(rows[0].key);
    expect(attachmentRows("account1", [{ ...clean, attachment_evidence: { status: "complete", references: [] } }])).toEqual([]);
    expect(mergeAttachmentProjection(capability, undefined)?.status).toBe("limited");
  });
});
