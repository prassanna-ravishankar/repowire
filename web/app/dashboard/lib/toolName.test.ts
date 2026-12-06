import { describe, expect, it } from "vitest";
import { SERVER_PALETTE, fnv1a, humanize, serverSlot, toolLabel } from "./toolName";

describe("tool names", () => {
  it("reads MCP tools as words with their server, both runtimes and older daemons", () => {
    expect(toolLabel({ name: "mcp__repowire__notify_peer", server: "repowire", tool: "notify_peer" })).toEqual({ name: "Notify peer", server: "repowire" });
    expect(toolLabel({ name: "repowire__ack", server: "repowire", tool: "ack" })).toEqual({ name: "Ack", server: "repowire" }); // Codex
    expect(toolLabel({ name: "mcp__claude-artifacts__read_artifact" })).toEqual({ name: "Read artifact", server: "claude-artifacts" }); // older daemon
    expect(toolLabel({ name: "mcp__context7__query-docs" })).toEqual({ name: "Query docs", server: "context7" });
  });

  it("keeps built-in names, putting snake_case into words", () => {
    expect(toolLabel({ name: "Bash" })).toEqual({ name: "Bash" });
    expect(toolLabel({ name: "WebFetch" })).toEqual({ name: "WebFetch" });
    expect(toolLabel({ name: "exec_command" })).toEqual({ name: "Exec command" });
    expect(toolLabel({ name: "shell" })).toEqual({ name: "Shell" });
    expect(humanize("__")).toBe("__");
  });
});

describe("server colours", () => {
  // The test vectors in docs/reference/server-colours.md: iOS checks the same.
  it("hash each server to the same slot, everywhere", () => {
    const vectors: [string, number, string][] = [
      ["repowire", 0x3fcf1f40, "blue"],
      ["claude-artifacts", 0x434f87cd, "pink"],
      ["context7", 0x839ea611, "teal"],
      ["tmux-mcp", 0xd4543a92, "green"],
      ["easel", 0xd9382c89, "violet"],
      ["plugin_repowire-remote_repowire-remote", 0xa067b3fe, "slate"],
    ];
    for (const [server, hash, colour] of vectors) {
      expect(fnv1a(server)).toBe(hash);
      expect(SERVER_PALETTE[serverSlot(server)]).toBe(colour);
    }
    expect(serverSlot("Repowire")).toBe(serverSlot("repowire"));
  });
});
