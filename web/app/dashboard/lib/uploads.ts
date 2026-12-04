// The files of one message, uploaded one at a time (the daemon's limit is per
// file), as iOS does (#896). A file already uploaded is never uploaded again:
// a retry sends what landed and uploads only the rest, so a send that failed
// after its upload leaves no unreferenced upload on the daemon.

import type { AttachmentRef } from "../types";

/** How long one upload may take, as iOS's URLSession default. */
export const UPLOAD_TIMEOUT_MS = 60_000;

// Each file's ref the moment it lands, keyed by the File itself: the draft
// keeps the same File across a retry; a removed or replaced file is a new one.
const landed = new WeakMap<File, Map<string, AttachmentRef>>();

export const MAX_ATTACHMENT_COUNT = 10;
export const MAX_ATTACHMENT_BYTES = 10 * 1024 * 1024;

/** Reject the whole selection before any upload, including later files. */
export function attachmentLimitError(files: File[]): string | null {
  if (files.length > MAX_ATTACHMENT_COUNT) return `Up to ${MAX_ATTACHMENT_COUNT} attachments in one message.`;
  const oversized = files.find((file) => file.size > MAX_ATTACHMENT_BYTES);
  return oversized
    ? `That file is ${oversized.size.toLocaleString("en-US")} bytes. Attachments can be up to 10 MB.`
    : null;
}

export type Uploaded = { refs: AttachmentRef[] } | { error: string };

/** Why one upload failed, in a few words: the daemon's own, else what happened. */
async function failure(res: Response): Promise<string> {
  const data = (await res.json().catch(() => null)) as { error?: unknown; detail?: unknown } | null;
  const said = typeof data?.detail === "string" ? data.detail : typeof data?.error === "string" ? data.error : null;
  return said || `error ${res.status}`;
}

async function upload(apiBase: string, file: File, timeoutMs: number): Promise<AttachmentRef | string> {
  const body = new FormData();
  body.append("file", file);
  try {
    const res = await fetch(`${apiBase}/attachments`, { method: "POST", body, credentials: "include", signal: AbortSignal.timeout(timeoutMs) });
    if (!res.ok) return await failure(res);
    return (await res.json()) as AttachmentRef;
  } catch (e) {
    return (e as { name?: unknown } | null)?.name === "TimeoutError" ? "timed out" : "network error";
  }
}

/**
 * Each file's ref, in order. `starting` is told which one goes up next
 * ("Uploading 2 of 2…"); a failure names it: "Attachment 2 of 2 didn't
 * upload (timed out)". What landed before the failure is kept for the retry.
 */
export async function uploadAll(
  apiBase: string,
  files: File[],
  starting: (number: number, count: number) => void,
  timeoutMs = UPLOAD_TIMEOUT_MS,
): Promise<Uploaded> {
  const invalid = attachmentLimitError(files);
  if (invalid) return { error: invalid };
  const refs: AttachmentRef[] = [];
  for (const [i, file] of files.entries()) {
    const known = landed.get(file)?.get(apiBase);
    if (known) {
      refs.push(known);
      continue;
    }
    starting(i + 1, files.length);
    const got = await upload(apiBase, file, timeoutMs);
    if (typeof got === "string") return { error: `Attachment ${i + 1} of ${files.length} didn't upload (${got})` };
    let byBase = landed.get(file);
    if (!byBase) {
      byBase = new Map();
      landed.set(file, byBase);
    }
    byBase.set(apiBase, got);
    refs.push(got);
  }
  return { refs };
}
