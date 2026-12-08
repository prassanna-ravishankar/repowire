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

  it("offers Done for a question with no options: an empty reply closes it", () => {
    expect(askAnswers({ approval: false, options: [] })).toEqual([expect.objectContaining({ title: "Done", text: "" })]);
  });
});
