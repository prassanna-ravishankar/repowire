import { describe, expect, it } from "vitest";
import { callSummary, duration, elapsed, statusOf, tally, type ToolCall } from "./agentTree";

describe("callSummary", () => {
  it("reads the telling field of a call's input", () => {
    expect(callSummary('{"command":"go test ./hub","description":"run tests"}')).toBe("go test ./hub");
    expect(callSummary('{"file_path":"/repo/web/app/page.tsx"}')).toBe("page.tsx");
    expect(callSummary('{"description":"Audit the app"}')).toBe("Audit the app");
    expect(callSummary("/root/fix_tests")).toBe("/root/fix_tests");
    expect(callSummary("{}")).toBe("");
  });

  it("decodes escapes in a cut input, and shows nothing rather than raw JSON", () => {
    const cut = '{"command":"cd /repo \\u0026\\u0026 git status \\u003e out","description":"x' + "y".repeat(300);
    expect(callSummary(cut.slice(0, 300) + "...")).toBe("cd /repo && git status > out");
    expect(callSummary('{"command":"echo \\u00')).toBe("echo");
    expect(callSummary('{"content":"import x from \\"y\\";' + "z".repeat(300))).toBe("");
  });

  it("reads a field from input the daemon cut at 300 characters", () => {
    const cut = '{"command":"git log --oneline -5 && echo \\"done\\"","timeout":12' + "x".repeat(300);
    expect(callSummary(cut.slice(0, 300) + "...")).toBe('git log --oneline -5 && echo "done"');
  });
});

describe("duration", () => {
  it("reads short and long spans", () => {
    expect(duration(null)).toBe("");
    expect(duration(40)).toBe("<0.1s");
    expect(duration(400)).toBe("0.4s");
    expect(duration(12_300)).toBe("12s");
    expect(duration(185_000)).toBe("3m 05s");
    expect(duration(3_720_000)).toBe("1h 02m");
  });

  it("runs to now while a call runs", () => {
    const now = Date.parse("2026-12-06T10:00:30Z");
    expect(elapsed("2026-12-06T10:00:00Z", undefined, now)).toBe(30_000);
    expect(elapsed("2026-12-06T10:00:00Z", "2026-12-06T10:00:02Z", now)).toBe(2_000);
    expect(elapsed(undefined, undefined, now)).toBeNull();
  });
});

describe("tally", () => {
  it("counts a turn's tree, subagents' calls included; absent status is done", () => {
    const calls: ToolCall[] = [
      { name: "Bash", input: "", status: "failed" },
      { name: "Read", input: "" },
      {
        name: "Agent",
        input: "",
        status: "running",
        subagent: { id: "a", status: "running", text: "", tool_calls: [{ name: "Bash", input: "", status: "running" }, { name: "Grep", input: "", status: "done" }] },
      },
    ];
    expect(statusOf(calls[1])).toBe("done");
    expect(tally(calls)).toEqual({ calls: 5, running: 2, failed: 1, subagents: 1 });
  });
});
