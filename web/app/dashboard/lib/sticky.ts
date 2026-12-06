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
  onScroll: () => void;
}

/**
 * `ids` are the list's item ids, oldest first. A change that adds ids after
 * the newest one shown is an arrival; one that adds them before it (older
 * items paged in) is not, and never moves the reader.
 */
export function useSticky<S extends HTMLElement = HTMLDivElement, C extends HTMLElement = HTMLOListElement>(ids: string[]): Sticky<S, C> {
  const scroller = useRef<S>(null);
  const content = useRef<C>(null);
  const pinned = useRef(true);
  const lastTop = useRef(0);
  const newest = useRef<string | null>(null);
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

  // New items: follow them at the end, count them away from it.
  const key = ids.join("\n");
  useLayoutEffect(() => {
    const last = ids.length > 0 ? ids[ids.length - 1] : null;
    const previous = newest.current;
    newest.current = last;
    if (last === previous) return;
    if (pinned.current || previous === null) {
      toEnd();
      return;
    }
    const at = ids.lastIndexOf(previous);
    const arrived = at >= 0 ? ids.length - 1 - at : 1;
    if (arrived > 0) setUnseen((n) => n + arrived);
    // key stands for ids.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, toEnd]);

  const shown = ids.length > 0;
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
  }, [toEnd, shown]);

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

  return { scroller, content, atEnd, unseen, jump, onScroll };
}
