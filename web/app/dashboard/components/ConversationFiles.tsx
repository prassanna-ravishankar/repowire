import { attachmentRows, type AttachmentProjection } from "../lib/attachmentEvidence";
import { timeAgo } from "../lib/utils";
import type { ConvItem } from "../lib/conversation";

/** Contextual metadata inspection, never a file fetch or a new send target. */
export function ConversationFiles({ scope, items, projection, aggregate, hasOlder, onSource }: {
  scope: string; items: ConvItem[]; projection?: AttachmentProjection; aggregate: boolean; hasOlder: boolean; onSource: (id: string) => void;
}) {
  const rows = projection ? attachmentRows(scope, items) : [];
  const limited = projection?.status === "limited" || items.some(item => item.attachment_evidence?.status !== "complete");
  return <details className="border-t border-border-faint pt-2 text-sm" key={scope}>
    <summary className="flex min-h-11 w-fit cursor-pointer items-center py-2 focus-visible:outline-2 focus-visible:outline-accent text-fg-muted">Files{aggregate ? " · Every agent" : ""}</summary>
    <p className="text-xs text-fg-muted">From loaded Direct messages{aggregate ? " across agents" : ""}. {hasOlder ? "Older messages aren’t indexed until loaded." : "This is not a complete file history."}</p>
    {!projection ? <p className="py-2 text-fg-muted">File references aren’t available from this daemon.</p> : <>
      {limited && <p role="status" className="py-2 text-fg-muted">Some attachment metadata is unavailable or omitted.</p>}
      {!rows.length && <p className="py-2 text-fg-muted">{limited ? "No file references available in this loaded view." : "No file references in loaded Direct messages."}</p>}
      <ul className="max-h-64 overflow-auto">{rows.map(({ key, item, reference: ref }) => <li key={key} className="border-t border-border-faint py-3">
        <p className="break-words font-medium">{ref.filename || "Attachment"}</p>
        <p className="break-words text-xs text-fg-muted">{ref.content_type || "Type not recorded"}{ref.size !== undefined ? ` · ${ref.size.toLocaleString()} bytes` : ""}</p>
        <p className="break-words text-xs text-fg-muted">Shared by {item.from?.label || item.from?.name || "unknown sender"} · Conversation with {item.peer_label || item.peer_name || item.peer} · {item.remote?.machine || "Source machine not recorded"}</p>
        <p className="text-xs text-fg-muted">{item.created_at ? <time dateTime={item.created_at}>{timeAgo(item.created_at)}</time> : "Time not recorded"}</p>
        <p className="text-xs text-fg-muted">File location not verified. Opening is unavailable.</p>
        <button type="button" className="min-h-11 py-2 underline underline-offset-4 hover:text-accent focus-visible:outline-2 focus-visible:outline-accent" onClick={() => onSource(item.id)}>View source message</button>
      </li>)}</ul>
    </>}
  </details>;
}
