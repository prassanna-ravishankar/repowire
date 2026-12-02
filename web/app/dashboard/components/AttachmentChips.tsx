import { Paperclip } from "lucide-react";
import { cn } from "../lib/utils";
import type { AttachmentRef } from "../types";

/** A message's attachments as chips that download through the daemon. */
export function AttachmentChips({
  attachments,
  apiBase,
  compact = false,
}: {
  attachments?: AttachmentRef[];
  apiBase: string;
  compact?: boolean;
}) {
  if (!attachments || attachments.length === 0) return null;
  return (
    <div className={cn("mt-2 flex flex-wrap gap-1.5", compact && "mt-0")}>
      {attachments.map((attachment, index) => {
        const label = attachment.filename || attachment.path?.split("/").pop() || attachment.id || "attachment";
        const href = attachment.id ? `${apiBase}/attachments/${encodeURIComponent(attachment.id)}` : undefined;
        const chip = (
          <span className="inline-flex max-w-64 items-center gap-1.5 truncate rounded border border-border-faint bg-surface-container-low px-2 py-1 font-mono text-[11px] text-on-surface-variant">
            <Paperclip className="h-3 w-3 shrink-0 text-outline" aria-hidden="true" />
            <span className="truncate">{label}</span>
            {attachment.size ? <span className="shrink-0 text-outline">{Math.ceil(attachment.size / 1024)}KB</span> : null}
          </span>
        );
        return href ? (
          <a key={`${attachment.id}-${index}`} href={href} className="hover:brightness-110">
            {chip}
          </a>
        ) : (
          <span key={`${label}-${index}`}>{chip}</span>
        );
      })}
    </div>
  );
}
