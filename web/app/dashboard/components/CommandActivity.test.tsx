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


it("renders metadata as plain labels and explicit omissions without command controls", () => {
  const { container } = render(<CommandActivity row={{ kind: "mcp", id: "tool", firstAt: "t", turn: "source", lifecycle: "ended", outcome: "unknown", conflict: false, incomplete: false, sourceInconsistent: true, metadata: { server: "<script>server</script>", namespace: null, tool: "工具".repeat(20), labelsLimited: true, sourceInconsistent: true } }} />);
  fireEvent.click(screen.getByRole("button"));
  expect(screen.getByText(/Arguments, result text and error text not captured/)).toBeInTheDocument();
  expect(screen.getByText(/Source facts inconsistent/)).toBeInTheDocument();
  expect(screen.getByText(/Labels shortened/)).toBeInTheDocument();
  expect(screen.queryByText(/Exit code|Empty output|Output not supplied/)).toBeNull();
  expect(container.querySelector("script, a, img, pre")).toBeNull();
  expect(screen.getByText("Source turn: source")).toBeInTheDocument();
});


it("reveals full bounded tool labels after expanding beyond the clamped summary", () => {
  const namespace = "long-namespace-".repeat(6) + "end-of-namespace";
  const tool = "long-tool-".repeat(10) + "end-of-tool";
  render(<CommandActivity row={{ kind: "dynamic", id: "long", firstAt: "t", turn: "source", lifecycle: "ended", outcome: "unknown", conflict: false, incomplete: false, metadata: { server: null, namespace, tool, labelsLimited: false, sourceInconsistent: false } }} />);
  expect(screen.queryByText("Namespace")).toBeNull();
  fireEvent.click(screen.getByRole("button"));
  const details = screen.getByText("Namespace").parentElement!;
  expect(details.querySelector("dd")).toHaveTextContent(namespace);
  expect(details.querySelector("dd")).not.toHaveClass("line-clamp-3");
  expect(screen.getByText("Tool").parentElement!.querySelector("dd")).toHaveTextContent(tool);
});
