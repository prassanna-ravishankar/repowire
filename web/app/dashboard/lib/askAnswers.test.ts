import { describe, expect, it } from "vitest";
import { askAnswers } from "./askAnswers";

describe("askAnswers", () => {
  const options = [{ id: "allow", title: "Allow once" }, { id: "always", title: "Always allow" }];

  it("offers Deny first on an approval, then its options", () => {
    expect(askAnswers({ approval: true, options }).map((a) => a.title)).toEqual(["Deny", "Allow once", "Always allow"]);
    expect(askAnswers({ approval: true, options })[0]).toMatchObject({ outcome: "denied", danger: true });
  });

  it("offers a choice's options, with no Deny", () => {
    expect(askAnswers({ approval: false, options }).map((a) => a.option_id)).toEqual(["allow", "always"]);
  });

  it("offers Got it for an ask with no options", () => {
    expect(askAnswers({ approval: false, options: [] })).toEqual([expect.objectContaining({ title: "Got it", text: "Got it." })]);
  });
});
