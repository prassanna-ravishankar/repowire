import { afterEach, describe, expect, it, vi } from "vitest";
import { ANSWER_FAILED, DONE, answerAsk, askAnswers } from "./askAnswers";

describe("askAnswers", () => {
  const options = [{ id: "allow", title: "Allow once" }, { id: "always", title: "Always allow" }];

  it("offers Deny first on an approval, then its options", () => {
    expect(askAnswers({ approval: true, options }).map((a) => a.title)).toEqual(["Deny", "Allow once", "Always allow"]);
    expect(askAnswers({ approval: true, options })[0]).toMatchObject({ outcome: "denied", danger: true });
  });

  it("offers a choice's options, with no Deny", () => {
    expect(askAnswers({ approval: false, options }).map((a) => a.option_id)).toEqual(["allow", "always"]);
  });

  it("offers Done for a question with no options: an empty reply closes it", () => {
    expect(askAnswers({ approval: false, options: [] })).toEqual([expect.objectContaining({ title: "Done", text: "" })]);
  });
});

describe("answerAsk failures", () => {
  afterEach(() => vi.restoreAllMocks());

  it("shows a plain message for a refused answer, and logs the daemon's detail", async () => {
    const detail = "ask ask-7f3c91 is closed; use /answer ask-7f3c91 in Telegram";
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify({ detail }), { status: 422 }));
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const result = await answerAsk("http://daemon", { id: "inb-1", correlation_id: "ask-7f3c91" }, DONE);
    expect(result).toEqual({ error: ANSWER_FAILED });
    expect(result.error).not.toContain("ask-7f3c91");
    expect(warn.mock.calls.flat().join(" ")).toContain(detail);
  });

  it("shows the same message when the daemon can't be reached", async () => {
    vi.spyOn(globalThis, "fetch").mockRejectedValue(new TypeError("Failed to fetch http://daemon/inbox/inb-1/reply"));
    vi.spyOn(console, "warn").mockImplementation(() => {});
    expect(await answerAsk("http://daemon", { id: "inb-1" }, DONE)).toEqual({ error: ANSWER_FAILED });
  });
});
