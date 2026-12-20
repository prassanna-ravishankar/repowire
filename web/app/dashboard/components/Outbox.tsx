"use client";

import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from "react";
import { Paperclip } from "lucide-react";
import { fromHuman, newSendKey, sendConversation, type ConvItem, type SendBody, type SendResult } from "../lib/conversation";
import { uploadAll } from "../lib/uploads";
import { MessageBody } from "./MessageBody";

interface Outgoing {
  key: string;
  body: SendBody;
  files: File[];
  existing: Set<string>;
  progress?: string;
  error?: string;
  receipt?: SendResult;
}

interface Queue {
  sends: Outgoing[];
  receipt?: SendResult;
  revision: number;
}

const empty: Queue = { sends: [], revision: 0 };
function useQueues() {
  return useState<Record<string, Queue>>({});
}
const Queues = createContext<ReturnType<typeof useQueues> | null>(null);

// The dashboard owns in-flight sends, including File objects, for this tab.
// Both views of a recipient see the same queue, even after switching away.
export function OutboxProvider({ children }: { children: ReactNode }) {
  return <Queues.Provider value={useQueues()}>{children}</Queues.Provider>;
}

export function useRecipientQueue(apiBase: string, scope: string | null, peer: string | null, machine?: string) {
  const local = useQueues();
  const [queues, setQueues] = useContext(Queues) ?? local;
  const key = JSON.stringify([apiBase, scope, machine, peer]);
  const change = useCallback((update: (queue: Queue) => Queue) => {
    setQueues(previous => ({ ...previous, [key]: update(previous[key] ?? empty) }));
  }, [setQueues, key]);
  return { ...(queues[key] ?? empty), change, key };
}

export type RecipientQueue = ReturnType<typeof useRecipientQueue>;

// The conversation event can arrive before the POST response. Only count a
// new echo, never an older identical message already visible at submission.
function echoed(send: Outgoing, items: ConvItem[]) {
  if (send.receipt?.answered) return items.some(item => item.id === send.receipt?.id && item.answer);
  if (send.receipt?.id) return items.some(item => item.id === send.receipt?.id);
  if (send.error) return false;
  return items.some(item => {
    if (item.id === send.body.in_reply_to && item.answer?.text === send.body.text) return true;
    return !send.existing.has(item.id) && fromHuman(item) && !!send.body.text &&
      (item.text ?? item.excerpt) === send.body.text;
  });
}

export function useOutbox(apiBase: string, queue: RecipientQueue, items?: ConvItem[]) {
  const { sends, receipt, change } = queue;
  const visible = items ? sends.filter(send => !echoed(send, items)) : sends.filter(send => !send.receipt);
  // Only an exact receipt can retire a send. A text match before the POST
  // returns is provisional: a later failure must still be retryable.
  useEffect(() => {
    if (!items) return;
    const retired = new Set(sends.filter(send => send.receipt && echoed(send, items)).map(send => send.key));
    if (retired.size) change(prev => ({ ...prev, sends: prev.sends.filter(send => !retired.has(send.key)) }));
  }, [sends, items, change]);
  const sending = sends.some(send => !send.receipt && !send.error);
  const remove = (key: string) => change(prev => ({ ...prev, sends: prev.sends.filter(send => send.key !== key) }));

  async function deliver(send: Outgoing) {
    const update = (patch: Partial<Outgoing>) => change(prev => ({
      ...prev, sends: prev.sends.map(entry => entry.key === send.key ? { ...entry, ...patch } : entry),
    }));
    update({ error: undefined, progress: undefined });
    let body = send.body;
    if (send.files.length) {
      const uploaded = await uploadAll(apiBase, send.files, (n, count) => update({ progress: `Uploading ${n} of ${count}…` }));
      if ("error" in uploaded) {
        update({ error: uploaded.error });
        return;
      }
      body = { ...body, attachments: uploaded.refs.map(ref => ({ ...ref })) };
      update({ progress: undefined });
    }
    const result = await sendConversation(apiBase, body, send.key);
    if (!result.ok) {
      update({ error: result.error ?? "Send failed" });
      return;
    }
    // Expanded has no conversation feed. In chat keep the bubble until
    // the server row takes its place, even on a slow refresh.
    const earlierAnswer = result.answered && result.id && !send.existing.has(result.id);
    if (items && result.id && !earlierAnswer) update({ receipt: result });
    else remove(send.key);
    change(prev => ({
      ...prev, receipt: earlierAnswer ? { ...result, id: undefined } : result, revision: prev.revision + 1,
    }));
  }

  function submit(body: SendBody, files: File[]) {
    const send = { key: newSendKey(), body, files, existing: new Set(items?.map(item => item.id)) };
    change(prev => ({ ...prev, receipt: undefined, sends: [...prev.sends, send] }));
    void deliver(send);
  }

  const bubbles = visible.map(send => (
    <div key={send.key} className="mt-2 ml-auto w-fit max-w-[80%] rounded-lg bg-accent/10 px-3 py-1.5">
      {send.body.text && <MessageBody text={send.body.text} className="text-[14px] leading-6 text-fg" />}
      {send.files.map((file, i) => (
        <div key={i} className="flex items-center gap-1 text-xs text-fg-muted">
          <Paperclip className="size-3 shrink-0" /><span className="truncate">{file.name}</span>
        </div>
      ))}
      {send.error ? (
        <div role="alert" className="mt-1 flex flex-wrap items-center gap-2 text-xs text-danger">
          <span>{send.error}</span>
          <button disabled={sending} className="underline disabled:opacity-40" onClick={() => void deliver(send)}>Retry</button>
          <button className="text-fg-muted underline" onClick={() => remove(send.key)}>Dismiss</button>
        </div>
      ) : (
        <div role="status" className="mt-0.5 flex items-center justify-end gap-1.5 font-mono text-[10px] uppercase tracking-[0.08em] text-fg-subtle">
          {!send.receipt && <span aria-hidden className="size-1.5 rounded-full bg-accent motion-safe:animate-pulse" />}
          {send.receipt ? (send.receipt.warning ? "Unconfirmed" : "Sent") : send.progress ?? "Sending…"}
        </div>
      )}
    </div>
  ));
  return { submit, sending, bubbles, receipt, inline: !items };
}
