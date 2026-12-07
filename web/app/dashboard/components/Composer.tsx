"use client";

// The composer: what the human sends to one agent. A send answers the
// agent's newest open ask (shown as "Replying to", dismissable with Esc), or
// the item picked with Reply, else it is a new message. Simplified shows it
// under the conversation, Expanded under the agent's work (AgentComposer).

import { useEffect, useMemo, useRef, useState, type ClipboardEvent, type DragEvent, type KeyboardEvent } from "react";
import { CornerDownRight, Loader2, Paperclip, Send, X } from "lucide-react";
import { cn } from "../lib/utils";
import { sendConversation, useOpenAsks, type ConvItem, type OpenAsk } from "../lib/conversation";
import { noAddressText } from "../lib/machines";
import { useHandleOf, useNameOf, type Party } from "../lib/names";
import { attachmentLimitError, uploadAll } from "../lib/uploads";

/**
 * The open ask the next send answers: the newest here that text can answer (a
 * choice needs one of its options, so it is answered by its chips).
 */
export function newestOpenAsk(asks: OpenAsk[], peer: string): OpenAsk | null {
  const here = asks.filter((a) => a.peer === peer && a.question_kind !== "choice");
  if (here.length === 0) return null;
  return [...here].sort((a, b) => b.created_at.localeCompare(a.created_at))[0];
}

export function Composer({
  apiBase,
  peer,
  to,
  peerName,
  peerHandle,
  openAsk,
  replyTo,
  onClearReply,
  onSent,
  autoFocus = true,
}: {
  apiBase: string;
  peer: string;
  /** Where a new message goes; null for an agent elsewhere whose machine gave no address. */
  to: string | null;
  peerName: string;
  peerHandle: string;
  openAsk: OpenAsk | null;
  replyTo: ConvItem | null;
  onClearReply: () => void;
  onSent: () => void;
  /** Take the keys on a new agent (Simplified); Expanded leaves its own keys live. */
  autoFocus?: boolean;
}) {
  const [text, setText] = useState("");
  const [files, setFiles] = useState<File[]>([]);
  const [sending, setSending] = useState(false);
  const [status, setStatus] = useState<{ ok: boolean; message: string } | null>(null);
  const area = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  // The open ask the next send answers, until the human dismisses it. The
  // target is fixed when they start typing: an ask that arrives meanwhile
  // never takes their words. undefined: not typing yet, the chip follows.
  const [dismissed, setDismissed] = useState<string | null>(null);
  const [locked, setLocked] = useState<{ id: string; label: string } | null | undefined>(undefined);
  const chipAsk = openAsk && dismissed !== openAsk.id ? { id: openAsk.id, label: openAsk.excerpt } : null;
  const auto = locked === undefined ? chipAsk : locked;
  const target = useMemo(() => {
    if (replyTo) return { id: replyTo.id, label: replyTo.excerpt, explicit: true, answersAsk: replyTo.kind === "ask" && replyTo.state === "open" && replyTo.source === "inbox" };
    if (auto) return { ...auto, explicit: false, answersAsk: true };
    return null;
  }, [replyTo, auto]);
  const nameOf = useNameOf();
  const asker = replyTo?.from ? nameOf(replyTo.from) : peerName;
  const prompt = !target ? `Message ${peerName}` : target.answersAsk ? `Reply to ${asker}` : "Reply";

  // A new agent, or a Reply picked: the composer takes the keys.
  useEffect(() => {
    if (autoFocus || replyTo) area.current?.focus();
  }, [peer, replyTo, autoFocus]);

  const edit = (value: string) => {
    if (!text && value) setLocked(replyTo ? null : chipAsk);
    if (!value) setLocked(undefined);
    setText(value);
  };
  const dismiss = () => {
    if (target?.explicit) {
      onClearReply();
      return;
    }
    if (target) setDismissed(target.id);
    if (locked !== undefined) setLocked(null);
  };
  const attach = (picked: File[]) => {
    if (picked.length === 0) return;
    const next = [...files, ...picked];
    const invalid = attachmentLimitError(next);
    if (invalid) {
      setStatus({ ok: false, message: invalid });
      return;
    }
    setStatus(null);
    setFiles(next);
  };

  const send = async () => {
    const body = text.trim();
    if ((!body && files.length === 0) || sending) return;
    if (!target && to === null) {
      setStatus({ ok: false, message: noAddressText(peerHandle) });
      return;
    }
    setSending(true);
    setStatus(null);
    let attachments: Record<string, unknown>[] | undefined;
    if (files.length > 0) {
      const uploaded = await uploadAll(apiBase, files, (n, count) => setStatus({ ok: true, message: `Uploading ${n} of ${count}…` }));
      if ("error" in uploaded) {
        setSending(false);
        setStatus({ ok: false, message: uploaded.error });
        return;
      }
      attachments = uploaded.refs as unknown as Record<string, unknown>[];
    }
    // A reply goes to its item's own peer: to is left out.
    const result = await sendConversation(apiBase, { text: body, to: target ? undefined : (to ?? undefined), in_reply_to: target?.id, attachments });
    setSending(false);
    if (!result.ok) {
      setStatus({ ok: false, message: result.error ?? "Send failed" });
      return;
    }
    setText("");
    setFiles([]);
    setLocked(undefined);
    onClearReply();
    onSent();
    setStatus({ ok: true, message: result.answered ? "Answered" : "Sent" });
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      void send();
    } else if (e.key === "Escape") {
      // Esc lets go in steps: the reply target, then the field itself, so
      // the page's one-key shortcuts (t, a, c) work again.
      e.preventDefault();
      if (target) dismiss();
      else e.currentTarget.blur();
    }
  };
  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    const pasted = Array.from(e.clipboardData?.files ?? []);
    if (pasted.length > 0) {
      e.preventDefault();
      attach(pasted);
    }
  };
  const onDrop = (e: DragEvent<HTMLDivElement>) => {
    const dropped = Array.from(e.dataTransfer?.files ?? []);
    if (dropped.length > 0) {
      e.preventDefault();
      attach(dropped);
    }
  };

  return (
    <div className="border-t border-border-faint bg-page px-4 py-3 md:px-6" onDragOver={(e) => e.preventDefault()} onDrop={onDrop}>
      <div className="mx-auto max-w-3xl">
        {target && (
          <div className="mb-2 flex items-center gap-2 rounded border border-border-faint bg-sunken px-2 py-1 font-mono text-[11px] text-fg-subtle" data-testid="replying-to">
            <CornerDownRight className="h-3.5 w-3.5 shrink-0" />
            <span className="shrink-0">Replying to</span>
            <span className="min-w-0 flex-1 truncate text-fg">{target.label}</span>
            <button aria-label="Send as a new message instead" title="Send as a new message (Esc)" onClick={dismiss} className="shrink-0 hover:text-fg">
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        )}
        {files.length > 0 && (
          <div className="mb-2 flex flex-wrap gap-1.5" data-testid="composer-files">
            {files.map((file, index) => (
              <span key={`${file.name}-${index}`} className="inline-flex max-w-64 items-center gap-1.5 rounded border border-border-faint bg-sunken px-2 py-1 font-mono text-[11px] text-fg-muted">
                <Paperclip className="h-3 w-3 shrink-0" />
                <span className="truncate">{file.name}</span>
                <button aria-label={`Remove ${file.name}`} onClick={() => setFiles(files.filter((_, i) => i !== index))} className="hover:text-fg">
                  <X className="h-3 w-3" />
                </button>
              </span>
            ))}
          </div>
        )}
        <div className="flex items-end gap-2">
          <button onClick={() => picker.current?.click()} aria-label="Attach files" title="Attach files" className="inline-flex h-[38px] w-[38px] shrink-0 items-center justify-center rounded-md border border-border text-fg-subtle hover:text-fg">
            <Paperclip className="h-4 w-4" />
          </button>
          <input
            ref={picker}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              attach(Array.from(e.target.files ?? []));
              e.target.value = "";
            }}
          />
          <textarea
            ref={area}
            value={text}
            onChange={(e) => edit(e.target.value)}
            onKeyDown={onKey}
            onPaste={onPaste}
            rows={1}
            placeholder={prompt}
            aria-label={prompt}
            data-testid="composer"
            className="max-h-48 min-h-[38px] flex-1 resize-y rounded-md border border-border bg-surface px-3 py-2 text-[14px] text-fg placeholder:text-fg-subtle focus:border-accent focus:outline-none"
          />
          <button onClick={() => void send()} disabled={sending || (!text.trim() && files.length === 0)} aria-label="Send" className="inline-flex h-[38px] items-center justify-center rounded-md bg-accent px-3 text-on-accent disabled:opacity-40">
            {sending ? <Loader2 className="h-4 w-4 animate-spin" /> : <Send className="h-4 w-4" />}
          </button>
        </div>
        {status && (
          <p role="status" className={cn("mt-1 font-mono text-[11px]", status.ok ? "text-fg-subtle" : "text-danger")}>
            {status.message}
          </p>
        )}
      </div>
    </div>
  );
}

/**
 * The composer under an agent's Expanded view: the same send as Simplified,
 * to that agent. It reads only the open asks (not the conversation), so a send
 * answers the agent's newest open ask as it would there.
 */
export function AgentComposer({
  apiBase,
  peer,
  to,
  party,
  signal,
  scopeKey = apiBase,
  onSent,
}: {
  apiBase: string;
  peer: string;
  to: string | null;
  party: Party;
  /** Bumped on conversation events: the open asks are read again. */
  signal: number;
  scopeKey?: string;
  onSent?: () => void;
}) {
  const nameOf = useNameOf();
  const handleOf = useHandleOf();
  const [sent, setSent] = useState(0);
  const openAsks = useOpenAsks(apiBase, peer, signal + sent, scopeKey);
  return (
    <Composer
      apiBase={apiBase}
      peer={peer}
      to={to}
      peerName={nameOf(party)}
      peerHandle={handleOf(party)}
      openAsk={newestOpenAsk(openAsks, peer)}
      replyTo={null}
      onClearReply={() => {}}
      onSent={() => {
        setSent((n) => n + 1);
        onSent?.();
      }}
      autoFocus={false}
    />
  );
}
