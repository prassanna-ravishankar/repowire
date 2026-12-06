import Foundation
import Testing

@testable import RepowireKit

/// Tool rows never show a raw `mcp__server__tool`: the tool in words, and its server.
struct ToolNameTests {
    @Test func claudeFormSplitsServerAndTool() {
        let name = ToolName("mcp__repowire__notify_peer")
        #expect(name.server == "repowire")
        #expect(name.tool == "notify_peer")
        #expect(name.title == "notify peer")
        #expect(ToolName("mcp__context7__query-docs") == ToolName("context7__query-docs"))
        #expect(ToolName("mcp__context7__query-docs").title == "query docs")
    }

    @Test func codexFormSplitsServerAndTool() {
        // The Codex bridge joins the item's server and tool with `__` (#959).
        let name = ToolName("github__create_pull_request")
        #expect(name.server == "github")
        #expect(name.title == "create pull request")
    }

    @Test func aPlainToolHasNoServer() {
        #expect(parts("Bash") == [nil, "Bash"])
        #expect(ToolName("Bash").title == "bash")
        #expect(ToolName("WebFetch").title == "web fetch")
        #expect(ToolName("exec_command").title == "exec command")
        #expect(ToolName("apply_patch").server == nil)
    }

    @Test func oddNamesStillRead() {
        // A server's own name keeps its single underscores and dashes.
        let plugin = ToolName("mcp__plugin_repowire-remote_repowire-remote__authenticate")
        #expect(plugin.server == "plugin_repowire-remote_repowire-remote")
        #expect(plugin.title == "authenticate")
        // Only the first `__` after the server splits.
        #expect(parts("mcp__a__b__c") == ["a", "b__c"])
        #expect(ToolName("mcp__a__b__c").title == "b c")
        // No tool, or no server: a plain name.
        #expect(parts("mcp__repowire") == [nil, "repowire"])
        #expect(ToolName("mcp__").title == "mcp")
        #expect(parts("__tool") == [nil, "__tool"])
        #expect(ToolName("__tool").title == "tool")
        #expect(ToolName("server__").server == nil)
        #expect(ToolName("").title == "")
        #expect(ToolName("HTMLParser").title == "html parser")
        #expect(ToolName("readFile2Now").title == "read file2 now")
        #expect(ToolName("___").title == "___")
    }

    @Test func aServerAlwaysTakesTheSameTint() {
        // FNV-1a, pinned, so the web can check it computes the same.
        #expect(ToolTint.index(for: "repowire") == 2)
        #expect(ToolTint.index(for: "Repowire") == 2)
        #expect(ToolTint.index(for: "context7") == 1)
        #expect(ToolTint.index(for: "playwright") == 0)
        let spread = Set(["repowire", "github", "context7", "playwright", "deepwiki", "slack", "linear", "sentry"].map(ToolTint.index))
        #expect(spread.count >= 4, "A handful of servers spread across the palette")
        #expect((0..<1000).allSatisfy { ToolTint.palette.indices.contains(ToolTint.index(for: "server-\($0)")) })
    }

    @Test func everyTintReadsInBothThemes() {
        // Theme.Palette page and surface, light then dark.
        let light: [UInt32] = [0xFCFBFA, 0xFFFFFF, 0xF7F6F3]
        let dark: [UInt32] = [0x000000, 0x1C1C1E]
        for tint in ToolTint.palette {
            for ground in light { #expect(ToolTint.contrast(tint.light, ground) >= 4.5, "\(String(tint.light, radix: 16))") }
            for ground in dark { #expect(ToolTint.contrast(tint.dark, ground) >= 4.5, "\(String(tint.dark, radix: 16))") }
        }
        #expect(abs(ToolTint.contrast(0x000000, 0xFFFFFF) - 21) < 0.01)
    }
}

/// A name's server and tool, for comparing in one line.
private func parts(_ raw: String) -> [String?] {
    let name = ToolName(raw)
    return [name.server, name.tool]
}
