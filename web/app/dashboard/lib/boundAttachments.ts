/** A copied descriptor is a candidate only. Existing auth + origin response proof
 * must confirm it before any bytes can be exported. It is never a URL/token. */
export type LocalAttachmentBinding = { version: 1; store_id: string; instance_id: string };
export const MAX_BOUND_ATTACHMENT = 10 * 1024 * 1024;
const uuid = (x: unknown): x is string => typeof x === "string" && /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(x);
export function localAttachmentBinding(raw: unknown, id: string | null | undefined): LocalAttachmentBinding | undefined {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return undefined;
  const b = raw as Record<string, unknown>;
  return b.version === 1 && uuid(b.store_id) && uuid(b.instance_id) && id === b.instance_id
    ? { version: 1, store_id: b.store_id, instance_id: b.instance_id } : undefined;
}
export function attachmentProofSize(value: string | null): number | undefined {
  if (value === null || !/^(0|[1-9][0-9]*)$/.test(value)) return undefined;
  const n = Number(value); return Number.isSafeInteger(n) && n <= MAX_BOUND_ATTACHMENT ? n : undefined;
}
export function attachmentSaveName(value: string): string {
  const clean = value.replace(/[\u0000-\u001f\u007f/\\:]/g, "_").trim();
  return clean && clean !== "." && clean !== ".." ? Array.from(clean).slice(0, 128).join("") : "attachment.bin";
}
function responseSaveName(header: string | null): string {
  if (!header) return "attachment.bin";
  const encoded = /filename\*=utf-8''([^;]+)/i.exec(header);
  if (encoded) { try { return attachmentSaveName(decodeURIComponent(encoded[1])); } catch { return "attachment.bin"; } }
  const ordinary = /filename="((?:[^"\\]|\\.)*)"|filename=([^;]+)/i.exec(header);
  return attachmentSaveName(ordinary?.[1]?.replace(/\\(.)/g, "$1") || ordinary?.[2] || "attachment.bin");
}
export async function readBoundAttachment(apiBase: string, id: string, binding: LocalAttachmentBinding, signal: AbortSignal): Promise<{ blob: Blob; filename: string }> {
  if (!localAttachmentBinding(binding, id)) throw new Error("File binding is unavailable.");
  const url = new URL(`${apiBase}/attachments/${encodeURIComponent(id)}`, window.location.href);
  if (url.origin !== window.location.origin || url.username || url.password || url.hash || url.search) throw new Error("File connection is not the current authenticated origin.");
  const requestSignal = AbortSignal.any([signal, AbortSignal.timeout(60_000)]);
  const res = await fetch(url.toString(), { credentials: "include", redirect: "error", cache: "no-store", signal: requestSignal, headers: {
    "X-Repowire-Attachment-Binding-Version": "1", "X-Repowire-Attachment-Store": binding.store_id, "X-Repowire-Attachment-Instance": id,
  } });
  const size = attachmentProofSize(res.headers.get("X-Repowire-Attachment-Size"));
  const lengthHeader = res.headers.get("Content-Length");
  if (res.status !== 200 || res.redirected || (res.url && new URL(res.url).origin !== url.origin)
    || res.headers.get("X-Repowire-Attachment-Binding-Version") !== "1"
    || res.headers.get("X-Repowire-Attachment-Store") !== binding.store_id || res.headers.get("X-Repowire-Attachment-Instance") !== id
    || size === undefined || (lengthHeader !== null && attachmentProofSize(lengthHeader) !== size)) {
    await res.body?.cancel(); throw new Error((res.status === 401 || res.status === 403) ? "File authentication failed." : res.status === 404 ? "File is unavailable on this connection." : (res.status === 502 || res.status === 503) ? "File connection is unavailable." : "The file server did not confirm this exact upload.");
  }
  const reader = res.body?.getReader(); const chunks: BlobPart[] = []; let count = 0;
  const cancelled = () => { void reader?.cancel().catch(() => {}); };
  requestSignal.addEventListener("abort", cancelled, { once: true });
  try {
    if (!reader && size !== 0) throw new Error("The file response is incomplete.");
    while (reader) {
      requestSignal.throwIfAborted(); const next = await reader.read(); if (next.done) break;
      count += next.value.byteLength;
      if (count > size || count > MAX_BOUND_ATTACHMENT) throw new Error("The file response exceeds its verified size.");
      chunks.push(new Uint8Array(next.value));
    }
    requestSignal.throwIfAborted();
    if (count !== size) throw new Error("The file response is incomplete.");
    return { blob: new Blob(chunks, { type: "application/octet-stream" }), filename: responseSaveName(res.headers.get("Content-Disposition")) };
  } finally { requestSignal.removeEventListener("abort", cancelled); await reader?.cancel().catch(() => {}); reader?.releaseLock(); }
}
