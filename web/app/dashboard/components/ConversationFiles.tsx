import { useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import { readBoundAttachment, type LocalAttachmentBinding } from "../lib/boundAttachments";
import { attachmentRows, type AttachmentProjection } from "../lib/attachmentEvidence";
import { timeAgo } from "../lib/utils";
import type { ConvItem } from "../lib/conversation";

/** Contextual evidence; bytes are requested only by an explicit bound Save. */
export function ConversationFiles({ scope, items, projection, aggregate, hasOlder, onSource, apiBase = "" }: {
  apiBase?: string; scope: string; items: ConvItem[]; projection?: AttachmentProjection; aggregate: boolean; hasOlder: boolean; onSource: (id: string) => void;
}) {
  const rows = useMemo(() => projection ? attachmentRows(scope, items) : [], [scope, items, projection]);
  const pending = useRef<{ controller: AbortController; scope: string; key: string; instance: string; store: string } | null>(null);
  const urls = useRef(new Map<string, { scope: string; key: string; instance: string; store: string }>());
  const [note, setNote] = useState<{ scope: string; key: string; instance: string; text: string; phase: "pending" | "done" | "error" } | null>(null);
  const cleanup = useCallback(() => {
    pending.current?.controller.abort();
    for (const url of urls.current.keys()) URL.revokeObjectURL(url);
    urls.current.clear();
  }, []);
  useLayoutEffect(() => cleanup, [scope, cleanup]);
  useLayoutEffect(() => {
    const stillHere = (context: { scope: string; key: string; instance: string; store: string }) => context.scope === scope && rows.some(row => row.key === context.key && row.reference.local_open_binding?.instance_id === context.instance && row.reference.local_open_binding.store_id === context.store);
    const request = pending.current;
    if (request && !stillHere(request)) request.controller.abort();
    for (const [url, context] of urls.current) if (!stillHere(context)) { URL.revokeObjectURL(url); urls.current.delete(url); }
  }, [scope, rows]);
  const save = async (key: string, id: string, binding: LocalAttachmentBinding) => {
    if (pending.current && !pending.current.controller.signal.aborted) return;
    cleanup();
    const context = { scope, key, instance: binding.instance_id, store: binding.store_id };
    const request = { ...context, controller: new AbortController() }; pending.current = request;
    setNote({ ...context, text: "Preparing verified download…", phase: "pending" });
    try {
      const file = await readBoundAttachment(apiBase, id, binding, request.controller.signal);
      if (request.controller.signal.aborted || pending.current !== request) { if (pending.current === request) setNote({ ...context, text: "Download cancelled.", phase: "error" }); return; }
      const url = URL.createObjectURL(file.blob); urls.current.set(url, context);
      const link = document.createElement("a"); link.href = url; link.download = file.filename; link.click();
      setNote({ ...context, text: "Download prepared. A saved copy may outlive server retention.", phase: "done" });
    } catch (error) {
      if (pending.current === request) setNote({ ...context, phase: "error", text: request.controller.signal.aborted ? "Download cancelled." : error instanceof Error ? error.message : "File could not be read." });
    } finally { if (pending.current === request) pending.current = null; }
  };
  const visibleNote = note?.scope === scope && rows.some(row => row.key === note.key && row.reference.local_open_binding?.instance_id === note.instance) ? note.text : null;
  const busy = note?.scope === scope && note.phase === "pending";
  const limited = projection?.status === "limited" || items.some(item => item.attachment_evidence?.status !== "complete");
  return <details onToggle={event => { if (!event.currentTarget.open) cleanup(); }} className="border-t border-border-faint pt-2 text-sm" key={scope}>
    <summary className="flex min-h-11 w-fit cursor-pointer items-center py-2 focus-visible:outline-2 focus-visible:outline-accent text-fg-muted">Files{aggregate ? " · Every agent" : ""}</summary>
    <p className="text-xs text-fg-muted">From loaded Direct messages{aggregate ? " across agents" : ""}. {hasOlder ? "Older messages aren’t indexed until loaded." : "This is not a complete file history."}</p>
    {!projection ? <p className="py-2 text-fg-muted">File references aren’t available from this daemon.</p> : <>
      {limited && <p role="status" className="py-2 text-fg-muted">Some attachment metadata is unavailable or omitted.</p>}
      {!rows.length && <p className="py-2 text-fg-muted">{limited ? "No file references available in this loaded view." : "No file references in loaded Direct messages."}</p>}
      {visibleNote && <p role="status" className="py-2 text-fg-muted">{visibleNote}</p>}
      <ul className="max-h-64 overflow-auto">{rows.map(({ key, item, reference: ref }) => <li key={key} className="border-t border-border-faint py-3">
        <p className="break-words font-medium">{ref.filename || "Attachment"}</p>
        <p className="break-words text-xs text-fg-muted">{ref.content_type || "Type not recorded"}{ref.size !== undefined ? ` · ${ref.size.toLocaleString()} bytes` : ""}</p>
        <p className="break-words text-xs text-fg-muted">Shared by {item.from?.label || item.from?.name || "unknown sender"} · Conversation with {item.peer_label || item.peer_name || item.peer} · Conversation machine: {item.remote?.machine || "not recorded"}</p>
        <p className="text-xs text-fg-muted">{item.created_at ? <time dateTime={item.created_at}>{timeAgo(item.created_at)}</time> : "Time not recorded"}</p>
        <p className="text-xs text-fg-muted">{ref.local_open_binding ? "Upload candidate on this connection. Its exact bytes are verified before download." : "File location not verified. Opening is unavailable."}</p>
        {ref.local_open_binding && ref.attachment_id && <button type="button" disabled={busy} className="min-h-11 py-2 pr-4 disabled:opacity-50 underline underline-offset-4 hover:text-accent focus-visible:outline-2 focus-visible:outline-accent" onClick={() => { const id = ref.attachment_id, binding = ref.local_open_binding; if (id && binding) void save(key, id, binding); }}>Save a copy</button>}
        <button type="button" className="min-h-11 py-2 underline underline-offset-4 hover:text-accent focus-visible:outline-2 focus-visible:outline-accent" onClick={() => onSource(item.id)}>View source message</button>
      </li>)}</ul>
    </>}
  </details>;
}
