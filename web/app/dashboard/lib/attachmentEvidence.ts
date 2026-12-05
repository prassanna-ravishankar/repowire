import { localAttachmentBinding, type LocalAttachmentBinding } from "./boundAttachments";
import type { ConvItem, ConversationPage } from "./conversation";

export type AttachmentProjection = { version: 1; scope: "loaded_direct_items"; status: "complete" | "limited" };
export type AttachmentEvidence = { status: "complete" | "limited" | "unavailable"; references: AttachmentMetadata[]; omitted_count?: number };
export type AttachmentMetadata = { slot: number; local_open_binding?: LocalAttachmentBinding; attachment_id?: string; filename?: string; content_type?: string; size?: number; metadata_limited: boolean; storage_origin: { state: "unknown" } };
const object = (value: unknown): Record<string, unknown> | undefined => value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
const integer = (value: unknown): value is number => typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
const text = (value: unknown, max: number): string | undefined => typeof value === "string" && !/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(value) && new TextEncoder().encode(value).length <= max ? value : undefined;

export function attachmentProjection(value: unknown): AttachmentProjection | undefined {
  const p = object(value);
  return p?.version === 1 && p.scope === "loaded_direct_items" && (p.status === "complete" || p.status === "limited")
    ? { version: 1, scope: "loaded_direct_items", status: p.status } : undefined;
}
export function attachmentEvidence(value: unknown): AttachmentEvidence {
  const e = object(value);
  if (!e || !["complete", "limited", "unavailable"].includes(String(e.status)) || !Array.isArray(e.references)) return { status: "unavailable", references: [] };
  if (e.status === "unavailable") return { status: "unavailable", references: [] };
  let limited = e.status === "limited" || e.references.length > 10 || (integer(e.omitted_count) && e.omitted_count > 0) || ("omitted_count" in e && !integer(e.omitted_count));
  const slots = new Set<number>();
  const references: AttachmentMetadata[] = [];
  for (const raw of e.references.slice(0, 10)) {
    const r = object(raw);
    if (!r || !integer(r.slot) || slots.has(r.slot)) { limited = true; continue; }
    slots.add(r.slot);
    const id = text(r.attachment_id, 128) || undefined;
    const filename = text(r.filename, 256);
    const type = text(r.content_type, 128);
    const size = integer(r.size) ? r.size : undefined;
    const binding = localAttachmentBinding(r.local_open_binding, id);
    const metadataLimited = ("local_open_binding" in r && !binding) || r.metadata_limited !== false || ("attachment_id" in r && !id) || ("filename" in r && filename === undefined) || ("content_type" in r && type === undefined) || ("size" in r && size === undefined);
    if (!id && filename === undefined && type === undefined && size === undefined) { limited = true; continue; }
    limited ||= metadataLimited;
    references.push({ slot: r.slot, local_open_binding: binding, attachment_id: id, filename, content_type: type, size, metadata_limited: metadataLimited, storage_origin: { state: "unknown" } });
  }
  return { status: limited ? "limited" : "complete", references, ...(integer(e.omitted_count) ? { omitted_count: e.omitted_count } : {}) };
}
/** Optional metadata cannot invalidate otherwise readable conversation messages. */
export function attachmentPage(page: ConversationPage): ConversationPage {
  const projection = attachmentProjection(page.attachment_projection);
  return { ...page, attachment_projection: projection, items: (page.items ?? []).map(item => ({ ...item, attachment_evidence: projection ? attachmentEvidence(item.attachment_evidence) : undefined })) };
}
export function mergeAttachmentProjection(a: AttachmentProjection | undefined, b: AttachmentProjection | undefined): AttachmentProjection | undefined {
  return a || b ? { version: 1, scope: "loaded_direct_items", status: !a || !b || a.status === "limited" || b.status === "limited" ? "limited" : "complete" } : undefined;
}
export function attachmentRows(scope: string, items: ConvItem[]) {
  return items.flatMap(item => (item.attachment_evidence?.references ?? []).map(reference => ({
    key: JSON.stringify([scope, item.remote?.machine, item.peer, item.source, item.id, reference.slot]), item, reference,
  })));
}
