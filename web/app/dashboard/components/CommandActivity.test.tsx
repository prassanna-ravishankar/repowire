import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { CommandActivity } from "./CommandActivity";
import { activityRows, emptyActivity, mergeActivity } from "../lib/commandActivity";
import { observation } from "../lib/commandActivity.fixtures";
const scope = { key: "box", peerId: "p", runtimeSessionId: "runtime", durableSessionId: "durable" };

describe("command detail", () => {
  it("renders ended outcome separately and output as non-actionable plain text", () => {
    const row = activityRows(mergeActivity(emptyActivity("box"), [observation("completed")], scope))[0];
    const { container } = render(<CommandActivity row={row} />);
    const button = screen.getByRole("button");
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(screen.getByText(/Ended · succeeded · Partial coverage/)).toBeInTheDocument();
    fireEvent.click(button);
    expect(screen.getByText("<script>not HTML</script>")).toBeInTheDocument();
    expect(container.querySelector("script, a")).toBeNull();
    expect(screen.getByText("Exit code: 0")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /run|approve|send/i })).toBeNull();
  });
  it("retains unknown, truncated and missing output facts without a success icon", () => {
    render(<CommandActivity row={{ id: "x", firstAt: "t", turn: "t", lifecycle: "running", outcome: "unknown", conflict: false, incomplete: true, command: "long", commandCut: true, output: null }} />);
    fireEvent.click(screen.getByRole("button"));
    expect(screen.getByText(/Last observed running · Outcome unknown/)).toBeInTheDocument();
    expect(screen.getByText("Command · preview truncated")).toBeInTheDocument();
    expect(screen.getByText("Output not supplied")).toBeInTheDocument();
    expect(screen.getByText("Exit code unavailable")).toBeInTheDocument();
  });
});
