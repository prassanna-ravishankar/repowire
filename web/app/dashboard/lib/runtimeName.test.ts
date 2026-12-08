import { describe, expect, it } from "vitest";
import { runtimeName } from "./utils";

// The same map as the iOS app's Runtime.names: keep the two in step.
describe("runtimeName", () => {
  it("names the four runtimes as their products do", () => {
    expect(["claude-code", "codex", "opencode", "pi"].map(runtimeName)).toEqual(["Claude Code", "Codex", "OpenCode", "Pi"]);
  });

  it("shows an id it does not know as it is, and nothing for none", () => {
    expect(runtimeName("gemini-cli")).toBe("gemini-cli");
    expect(runtimeName(undefined)).toBe("");
  });
});
