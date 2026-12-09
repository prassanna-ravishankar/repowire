// The quick answers to an open ask to the human, one rule for every surface
// (the app's AskAnswer.all): an approval is Deny or one of its options; any
// other question is one of its options, or Done for one that only needs
// closing: an empty reply, which closes it without words. A written answer is a reply, not a chip.

import { DASHBOARD_SURFACE } from "./utils";

export interface AskAnswer {
  title: string;
  option_id?: string;
  /** Deny: the ask is answered with its outcome, naming no option. */
  outcome?: "denied";
  text?: string;
  danger?: boolean;
  hint?: string;
}

export interface AskShape {
  /** A tool-permission approval (question scope "tool_permission"). */
  approval: boolean;
  options: { id: string; title: string; description?: string | null }[];
}

export const DONE: AskAnswer = { title: "Done", text: "", hint: "Closes it without a reply" };

export function askAnswers(ask: AskShape): AskAnswer[] {
  const options = ask.options.map((o) => ({ title: o.title, option_id: o.id, hint: o.description ?? undefined }));
  if (ask.approval) return [{ title: "Deny", outcome: "denied", danger: true }, ...options];
  return options.length > 0 ? options : [DONE];
}

/** What a failed answer shows: the daemon's detail can name ask ids or chat
 * commands, so it goes to the console, never the screen (as on iOS). */
export const ANSWER_FAILED = "Couldn't send your answer. Try again.";

/**
 * Answers an open ask the human holds, as the dashboard surface. Deny goes
 * through /answer with its outcome; anything else is a reply to the inbox item.
 */
export async function answerAsk(
  apiBase: string,
  ask: { id: string; correlation_id?: string },
  answer: AskAnswer,
): Promise<{ action?: string; error?: string }> {
  try {
    const res = answer.outcome
      ? await fetch(`${apiBase}/answer`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ correlation_id: ask.correlation_id, outcome: answer.outcome, surface: DASHBOARD_SURFACE }),
        })
      : await fetch(`${apiBase}/inbox/${encodeURIComponent(ask.id)}/reply`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ surface: DASHBOARD_SURFACE, ...(answer.option_id ? { option_id: answer.option_id } : { text: answer.text ?? "" }) }),
        });
    const data = await res.json().catch(() => null);
    if (!res.ok) {
      console.warn(`answer ${ask.id} failed: ${res.status}`, typeof data?.detail === "string" ? data.detail : data);
      return { error: ANSWER_FAILED };
    }
    return { action: typeof data?.action === "string" ? data.action : answer.outcome };
  } catch (err) {
    console.warn(`answer ${ask.id} failed`, err);
    return { error: ANSWER_FAILED };
  }
}
