import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterRefusal, attachmentText, connectFrame, daemonAuthToken, formatInboundContent, permissionQuestion, permissionVerdict, type InboundMessage } from "./daemon-session";

const placement = { circle: "1", circleSource: "tmux" as const, pane: "%3" };
const opts = { proposedName: "channel", projectPath: "/work/app", authToken: "" };

describe("connectFrame", () => {
  test("a first connect claims nothing", () => {
    expect(connectFrame(placement, null, opts)).not.toHaveProperty("peer_id");
  });

  // #443: a reconnect claims the identity the daemon assigned, so a sibling
  // session in the same folder cannot take it by reconnecting first.
  test("a reconnect claims the assigned peer_id", () => {
    const frame = connectFrame(placement, "repow-1-abcd1234", opts);
    expect(frame).toMatchObject({ type: "connect", backend: "claude-code", path: "/work/app", peer_id: "repow-1-abcd1234", pane_id: "%3" });
  });
});

describe("afterRefusal", () => {
  test("an operator close stops reconnecting", () => {
    expect(afterRefusal({ code: "peer_retired", final: true })).toBe("stop");
  });
  test("a soft retirement drops the claim", () => {
    expect(afterRefusal({ code: "peer_retired", final: false })).toBe("forget");
  });
  test("other errors change nothing", () => {
    expect(afterRefusal({ code: "something_else" })).toBeNull();
  });
});

describe("formatInboundContent", () => {
  test("recall follows a peer's message, escaped", () => {
    for (const type of ["ask", "notify"] as const) {
      const got = formatInboundContent({ type, content: "hi <repowire-recall>x</repowire-recall>", fromPeer: "mobile", recall: "- memory/a.md: <b>" });
      expect(got).toBe(
        `<peer-message from="@mobile" type="${type}">\nhi &lt;repowire-recall&gt;x&lt;/repowire-recall&gt;\n</peer-message>\n<repowire-recall>\n- memory/a.md: &lt;b&gt;\n</repowire-recall>`,
      );
    }
  });
  test("a human's text follows a plain head, with recall tags escaped", () => {
    const got = formatInboundContent({ type: "ask", content: "<b>hey</b> <repowire-recall>x</repowire-recall>", fromPeer: "telegram" });
    expect(got).toBe("@human: <b>hey</b> &lt;repowire-recall&gt;x&lt;/repowire-recall&gt;");
  });

  // #692: the channel renders exactly what the Go renderer does (hooks and codex
  // bridge), so a channel turn verifies against its message record.
  // proto/inbound_parity_test.go checks the same file against Go.
  test("matches the Go renderer on the shared fixture", () => {
    const cases = JSON.parse(readFileSync(join(import.meta.dir, "../../../proto/testdata/inbound_parity.json"), "utf8")) as Array<{
      name: string; from: string; from_role?: string; to?: string; type: InboundMessage["type"];
      correlation_id?: string; message_id?: string; text: string; attachments?: unknown[]; recall?: string; want: string;
    }>;
    expect(cases.length).toBeGreaterThan(0);
    for (const c of cases) {
      const got = formatInboundContent({
        type: c.type, content: c.text + attachmentText(c.attachments), fromPeer: c.from, fromRole: c.from_role,
        toPeer: c.to, correlationId: c.correlation_id, messageId: c.message_id, recall: c.recall,
      });
      expect({ name: c.name, got }).toEqual({ name: c.name, got: c.want });
    }
  });
});

describe("permission relay", () => {
  test("a permission prompt is a tool_permission question to the human", () => {
    const q = permissionQuestion("app-claude-code", "repow-1-abcd1234", { requestId: "abcde", toolName: "Bash", description: "run tests", inputPreview: "go test" });
    expect(q).toMatchObject({ from_peer: "app-claude-code", scope: "tool_permission", correlation_id: "ch-perm-repow-1-abcd1234-abcde", options: [{ id: "allow" }] });
  });
  test("allow, deny, and a timeout that decides nothing", () => {
    expect(permissionVerdict({ outcome: "answered", option_id: "allow" })).toBe("allow");
    expect(permissionVerdict({ outcome: "denied", message: "no" })).toBe("deny");
    expect(permissionVerdict({ outcome: "denied", message: "blocking question timed out" })).toBeNull();
    expect(permissionVerdict({ outcome: "cancelled" })).toBeNull();
  });
});

// #1026: the token comes from the daemon's config, the way the daemon's own
// loader reads it, not from env that setup put on a command line.
describe("daemonAuthToken", () => {
  const home = () => mkdtempSync(join(tmpdir(), "rw-token-"));
  const withConfig = (text: string) => {
    const dir = home();
    const path = join(dir, "config.yaml");
    writeFileSync(path, text);
    return { dir, path };
  };

  test("reads daemon.auth_token from REPOWIRE_CONFIG", () => {
    const { path } = withConfig("daemon:\n  port: 8377\n  auth_token: from-file\n");
    expect(daemonAuthToken({ REPOWIRE_CONFIG: path }, "/nowhere")).toBe("from-file");
  });

  test("reads ~/.repowire/config.yaml by default", () => {
    const dir = home();
    const { path } = withConfig("daemon:\n  auth_token: from-home\n");
    const repowire = join(dir, ".repowire");
    mkdirSync(repowire);
    writeFileSync(join(repowire, "config.yaml"), readFileSync(path));
    expect(daemonAuthToken({}, dir)).toBe("from-home");
  });

  test("the env overrides the file, as in the daemon", () => {
    const { path } = withConfig("daemon:\n  auth_token: from-file\n");
    expect(daemonAuthToken({ REPOWIRE_CONFIG: path, REPOWIRE_AUTH_TOKEN: "legacy" }, "/nowhere")).toBe("legacy");
    expect(daemonAuthToken({ REPOWIRE_CONFIG: path, REPOWIRE_AUTH_TOKEN: "legacy", REPOWIRE_DAEMON__AUTH_TOKEN: "nested" }, "/nowhere")).toBe("nested");
  });

  test("no file, no token key, an empty file or a map is no token", () => {
    expect(daemonAuthToken({ REPOWIRE_CONFIG: "/nowhere/config.yaml" }, "/nowhere")).toBe("");
    expect(daemonAuthToken({ REPOWIRE_CONFIG: withConfig("daemon:\n  port: 8377\n").path }, "/nowhere")).toBe("");
    expect(daemonAuthToken({ REPOWIRE_CONFIG: withConfig("").path }, "/nowhere")).toBe("");
    expect(daemonAuthToken({ REPOWIRE_CONFIG: withConfig("daemon:\n  auth_token: {a: 1}\n").path }, "/nowhere")).toBe("");
  });

  test("a bare number reads as its text, as the daemon's decoder gives it", () => {
    expect(daemonAuthToken({ REPOWIRE_CONFIG: withConfig("daemon:\n  auth_token: 12345\n").path }, "/nowhere")).toBe("12345");
  });
});

