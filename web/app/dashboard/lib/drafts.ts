import { useSyncExternalStore } from "react";
import { clearProtected, markProtected } from "./protection";

// Per-peer compose draft store. Draft text and attachments live here (not in
// ComposeBar local state) so they survive peer switches and don't leak across
// peers via shared component state.
//
// Setters mark/clear protection SYNCHRONOUSLY (not via useEffect) so that
// between the user keystroke and the next render, useIsPeerProtected already
// reflects the new state. This closes the "passive effect race" window where
// an SSE event delivered after onChange but before the dirty-effect runs
// could leak through into the rendered thread.

type Listener = () => void;

interface Draft {
  text: string;
  files: File[];
}

const EMPTY_FILES: File[] = [];

const drafts = new Map<string, Draft>();
const listeners = new Map<string, Set<Listener>>();

function emit(peerId: string) {
  const set = listeners.get(peerId);
  if (!set) return;
  for (const l of set) l();
}

function getOrInit(peerId: string): Draft {
  let d = drafts.get(peerId);
  if (!d) {
    d = { text: "", files: EMPTY_FILES };
    drafts.set(peerId, d);
  }
  return d;
}

function isDirty(d: Draft): boolean {
  return d.text.trim().length > 0 || d.files.length > 0;
}

function syncProtection(peerId: string, before: boolean, after: boolean) {
  if (before === after) return;
  if (after) markProtected(peerId, "compose");
  else clearProtected(peerId, "compose");
}

export function getDraftText(peerId: string): string {
  return drafts.get(peerId)?.text ?? "";
}

export function getDraftFiles(peerId: string): File[] {
  return drafts.get(peerId)?.files ?? EMPTY_FILES;
}

export function setDraftText(peerId: string, text: string): void {
  if (!peerId) return;
  const d = getOrInit(peerId);
  if (d.text === text) return;
  const wasDirty = isDirty(d);
  d.text = text;
  syncProtection(peerId, wasDirty, isDirty(d));
  emit(peerId);
}

export function setDraftFiles(peerId: string, files: File[]): void {
  if (!peerId) return;
  const d = getOrInit(peerId);
  if (d.files.length === files.length && d.files.every((file, i) => file === files[i])) return;
  const wasDirty = isDirty(d);
  d.files = [...files];
  syncProtection(peerId, wasDirty, isDirty(d));
  emit(peerId);
}

export function clearDraft(peerId: string): void {
  if (!peerId) return;
  const d = drafts.get(peerId);
  if (!d) return;
  const wasDirty = isDirty(d);
  d.text = "";
  d.files = EMPTY_FILES;
  syncProtection(peerId, wasDirty, false);
  emit(peerId);
}

export function __resetDraftsForTests(): void {
  drafts.clear();
  // No emit — see note in protection.ts.
}

function subscribe(peerId: string) {
  return (listener: Listener) => {
    let set = listeners.get(peerId);
    if (!set) {
      set = new Set();
      listeners.set(peerId, set);
    }
    set.add(listener);
    return () => {
      set!.delete(listener);
      if (set!.size === 0) listeners.delete(peerId);
    };
  };
}

export function useDraftText(peerId: string): string {
  return useSyncExternalStore(
    subscribe(peerId),
    () => getDraftText(peerId),
    () => ""
  );
}

export function useDraftFiles(peerId: string): File[] {
  return useSyncExternalStore(
    subscribe(peerId),
    () => getDraftFiles(peerId),
    () => EMPTY_FILES
  );
}
