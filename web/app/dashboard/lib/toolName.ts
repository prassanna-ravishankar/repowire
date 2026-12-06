import type { ToolCall } from "./agentTree";

/**
 * The palette an MCP server's spanner is tinted from, in this order. Shared
 * with iOS: docs/reference/server-colours.md is the source, and the values
 * live in globals.css as --server-0 .. --server-6 for light and dark.
 */
export const SERVER_PALETTE = ["blue", "teal", "green", "amber", "pink", "violet", "slate"] as const;

/** FNV-1a (32-bit) over the UTF-8 bytes of the lowercased server name. */
export function fnv1a(text: string): number {
  let hash = 0x811c9dc5;
  for (const byte of new TextEncoder().encode(text.toLowerCase())) {
    hash ^= byte;
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash;
}

/** The palette slot a server always gets. */
export function serverSlot(server: string): number {
  return fnv1a(server) % SERVER_PALETTE.length;
}

/** snake_case, kebab-case and lowercase names read as words; names already capitalized (Bash, WebFetch) stay. */
export function humanize(name: string): string {
  if (!/[_-]/.test(name) && !/^[a-z]/.test(name)) return name;
  const words = name.split(/[_-]+/).filter(Boolean).join(" ").toLowerCase();
  return words ? words[0].toUpperCase() + words.slice(1) : name;
}

/**
 * What a tool row shows: the tool's name in words and, for an MCP tool, its
 * server. The daemon splits MCP names into server and tool; an older daemon
 * sends only Claude's mcp__server__tool, which is split here the same way.
 */
export function toolLabel(call: Pick<ToolCall, "name" | "server" | "tool">): { name: string; server?: string } {
  let { server, tool } = call;
  if (!server || !tool) {
    const match = /^mcp__(.+?)__(.+)$/.exec(call.name);
    if (match) [, server, tool] = match;
  }
  if (server && tool) return { name: humanize(tool), server };
  return { name: humanize(call.name) };
}
