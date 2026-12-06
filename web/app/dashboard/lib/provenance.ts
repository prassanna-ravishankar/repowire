// Who wrote a user turn in an agent's history, as the daemon records it
// (docs/reference/http-api.md, "Who wrote a transcript turn").

import type { AttachmentRef } from "../types";

/** Who wrote a user turn (docs/reference/http-api.md, "Who wrote a transcript turn"). */
export interface Provenance {
  sender: { kind: "peer" | "human" | "terminal" | "system" | "unknown"; name?: string; peer_id?: string; surface?: string };
  system_kind?: string;
  verified: boolean;
  message_kind?: string;
  message_id?: string;
  correlation_id?: string;
  /** What the message replies to (#717): an inbox item, an ask or a turn id. */
  in_reply_to?: string;
  delivered_as?: "push" | "nudge";
  body: string;
  attachments?: AttachmentRef[];
}

/** How a user turn is shown: who it is from, what to show, and how. */
export interface UserTurnView {
  label: string;
  body: string;
  /** "human" and "terminal" sit on the user's side; "peer" and "unknown" are messages in. */
  tone: "human" | "terminal" | "peer" | "unknown" | "system";
  unverified: boolean;
  attachments: AttachmentRef[];
}

/**
 * userTurnView reads a user turn's provenance. Without one (an older daemon)
 * the turn is shown as it always was. An unverified sender is the message's
 * own claim and is marked so.
 */
export function userTurnView(turn: { text: string; provenance?: Provenance }): UserTurnView {
  const p = turn.provenance;
  if (!p) return { label: "user", body: turn.text, tone: "human", unverified: false, attachments: [] };
  // The body is used as given, even when empty (an attachment-only message);
  // only a malformed payload without one falls back to the raw text.
  const body = p.body ?? turn.text;
  const attachments = p.attachments ?? [];
  switch (p.sender.kind) {
    case "system":
      return { label: (p.system_kind || "system").replace(/_/g, " "), body, tone: "system", unverified: false, attachments };
    case "terminal":
      return { label: "terminal", body, tone: "terminal", unverified: false, attachments };
    case "human": {
      const via = p.sender.surface ? ` via ${p.sender.surface}` : "";
      return { label: `${p.sender.name || "human"}${via}`, body, tone: "human", unverified: !p.verified, attachments };
    }
    case "peer":
      return { label: p.sender.name || "peer", body, tone: "peer", unverified: !p.verified, attachments };
    default:
      return { label: "unknown sender", body, tone: "unknown", unverified: true, attachments };
  }
}
