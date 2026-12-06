"use client";

// Stickiness for a list that grows at the bottom (the chat, an agent's work):
// a reader at the newest item stays there as items arrive; a reader who
// scrolled up keeps their place, and is told how many new items wait below.

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

/** Within this many pixels of the end counts as at the end. */
export const AT_END = 48;

export function gapToEnd(el: HTMLElement): number {
  return el.scrollHeight - el.scrollTop - el.clientHeight;
}

/**
 * The ids `next` added below what `prev` showed: those after the last id of
 * `prev` still present. Items paged in above it are not arrivals. With none
 * of `prev` left (a different list), every new id is.
 */
export function arrivals(prev: string[], next: string[]): string[] {
  const before = new Set(prev);
  let at = -1;
  for (let i = prev.length - 1; i >= 0 && at < 0; i--) at = next.lastIndexOf(prev[i]);
  return next.slice(at + 1).filter((id) => !before.has(id));
}

export interface Sticky<S extends HTMLElement, C extends HTMLElement> {
  /** The element that scrolls. */
  scroller: React.RefObject<S | null>;
  /** What it holds, when rows inside it can grow after the first paint. */
  content: React.RefObject<C | null>;
  /** The reader is at the newest item. */
  atEnd: boolean;
  /** Items that arrived below while the reader was away from the end. */
  unseen: number;
  /** Scroll to the newest item and follow from there. */
  jump: () => void;
  /**
   * Call before older items are loaded above: the row first in view stays
   * where it is when they land. Rows are found by `data-item-id`.
   */
  keep: () => void;
  onScroll: () => void;
}

/**
 * `ids` are the list's item ids, oldest first. `uncounted` names arrivals
 * that never count as unseen (the reader's own: sending one jumps instead).
 */
export function useSticky<S extends HTMLElement = HTMLDivElement, C extends HTMLElement = HTMLOListElement>(
  ids: string[],
  uncounted?: (id: string) => boolean,
): Sticky<S, C> {
  const scroller = useRef<S>(null);
  const content = useRef<C>(null);
  const pinned = useRef(true);
  const lastTop = useRef(0);
  const shown = useRef<string[]>([]);
  const kept = useRef<{ id: string; offset: number } | null>(null);
  const skip = useRef(uncounted);
  // Before the arrivals below read it.
  useLayoutEffect(() => {
    skip.current = uncounted;
  });
  const [atEnd, setAtEnd] = useState(true);
  const [unseen, setUnseen] = useState(0);

  const toEnd = useCallback((smooth = false) => {
    const el = scroller.current;
    if (!el) return;
    if (smooth && typeof el.scrollTo === "function") el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
    else el.scrollTop = el.scrollHeight;
    lastTop.current = el.scrollTop;
  }, []);

  const settle = useCallback((end: boolean) => {
    pinned.current = end;
    setAtEnd(end);
    if (end) setUnseen(0);
  }, []);

  const rowTop = (el: HTMLElement, id: string): number | null => {
    const row = el.querySelector<HTMLElement>(`[data-item-id="${CSS.escape(id)}"]`);
    return row ? row.getBoundingClientRect().top - el.getBoundingClientRect().top : null;
  };

  const keep = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    const top = el.getBoundingClientRect().top;
    const first = Array.from(el.querySelectorAll<HTMLElement>("[data-item-id]")).find((row) => row.getBoundingClientRect().bottom >= top);
    if (!first?.dataset.itemId) return;
    kept.current = { id: first.dataset.itemId, offset: first.getBoundingClientRect().top - top };
    pinned.current = false;
  }, []);

  // New items: follow them at the end, count them away from it.
  const key = ids.join("\n");
  useLayoutEffect(() => {
    const prev = shown.current;
    shown.current = ids;
    const el = scroller.current;
    const hold = kept.current;
    if (hold && el) {
      kept.current = null;
      const now = rowTop(el, hold.id);
      if (now !== null) el.scrollTop += now - hold.offset;
      lastTop.current = el.scrollTop;
      settle(gapToEnd(el) < AT_END);
      return;
    }
    if (prev.length === 0) {
      toEnd();
      return;
    }
    const added = arrivals(prev, ids);
    if (added.length === 0) return;
    if (pinned.current) {
      toEnd();
      return;
    }
    const counted = added.filter((id) => !skip.current?.(id)).length;
    if (counted > 0) setUnseen((n) => n + counted);
    // key stands for ids.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, toEnd, settle]);

  const any = ids.length > 0;
  // Rows that grow after the first paint (an image, a font, an expanded
  // subagent at the end) keep a reader at the end there.
  useEffect(() => {
    const el = scroller.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (pinned.current) toEnd();
    });
    observer.observe(el);
    if (content.current) observer.observe(content.current);
    return () => observer.disconnect();
  }, [toEnd, any]);

  // Only the reader's direction counts: moving up leaves the end, reaching
  // it rejoins. A scroll the browser makes on a resize moves nothing up.
  const onScroll = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    const top = el.scrollTop;
    if (gapToEnd(el) < AT_END) settle(true);
    else if (top < lastTop.current) settle(false);
    lastTop.current = top;
  }, [settle]);

  const jump = useCallback(() => {
    settle(true);
    toEnd(true);
  }, [settle, toEnd]);

  return { scroller, content, atEnd, unseen, jump, keep, onScroll };
}
