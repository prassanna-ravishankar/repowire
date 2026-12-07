import Foundation
import Testing

@testable import RepowireKit

/// Tool rows by the shared rules (docs/reference/server-colours.md): the tool
/// in words, its MCP server beside it, never a raw `mcp__server__tool`.
struct ToolNameTests {
    @Test func theDaemonsServerAndToolWin() {
        let name = ToolName(name: "mcp__repowire__notify_peer", server: "repowire", tool: "notify_peer")
        #expect(name == ToolName(name: "anything", server: "repowire", tool: "notify_peer"))
        #expect(name.server == "repowire")
        #expect(name.title == "Notify peer")
    }

    @Test func codexCarriesServerAndToolBesideItsName() {
        // Codex's name stays `<server>__<tool>`; its fields say which is which.
        let name = ToolName(name: "github__create_pull_request", server: "github", tool: "create_pull_request")
        #expect(name.server == "github")
        #expect(name.title == "Create pull request")
    }

    @Test func anOlderDaemonsClaudeNameIsSplitHere() {
        #expect(ToolName(name: "mcp__repowire__notify_peer") == ToolName(name: "", server: "repowire", tool: "notify_peer"))
        #expect(ToolName(name: "mcp__context7__query-docs").title == "Query docs")
        // At the first `__` after `mcp__`.
        let nested = ToolName(name: "mcp__srv__ns__tool")
        #expect(nested.server == "srv")
        #expect(nested.title == "Ns tool")
        // No tool after the server: not an MCP name.
        #expect(ToolName(name: "mcp__srv__").server == nil)
    }

    @Test func aBuiltInToolHasNoServer() {
        #expect(ToolName(name: "Bash") == ToolName(name: "Bash", server: "", tool: nil))
        #expect(ToolName(name: "Bash").server == nil)
        #expect(ToolName(name: "exec_command").title == "Exec command")
        // Without the daemon's fields, a Codex-style name is not split.
        #expect(ToolName(name: "github__create_pull_request").server == nil)
    }

    @Test func namesReadAsWords() {
        #expect(ToolName.humanize("notify_peer") == "Notify peer")
        #expect(ToolName.humanize("query-docs") == "Query docs")
        #expect(ToolName.humanize("ack") == "Ack")
        #expect(ToolName.humanize("Bash") == "Bash")
        #expect(ToolName.humanize("WebFetch") == "WebFetch")
        #expect(ToolName.humanize("Get_URL") == "Get url")
        #expect(ToolName.humanize("") == "")
    }

    /// The doc's test vectors: the same hash and slot as the web.
    @Test func serversHashToTheSharedSlots() {
        let vectors: [(String, UInt32, Int)] = [
            ("repowire", 0x3FCF_1F40, 0),
            ("context7", 0x839E_A611, 1),
            ("tmux-mcp", 0xD454_3A92, 2),
            ("claude-artifacts", 0x434F_87CD, 4),
            ("easel", 0xD938_2C89, 5),
            ("plugin_repowire-remote_repowire-remote", 0xA067_B3FE, 6),
        ]
        for (server, hash, slot) in vectors {
            #expect(ServerColour.hash(server) == hash, "\(server)")
            #expect(ServerColour.slot(for: server) == slot, "\(server)")
        }
        #expect(ServerColour.slot(for: "Repowire") == ServerColour.slot(for: "repowire"))
    }

    @Test func repowireIsBlue() {
        #expect(ServerColour.hash("repowire") == 0x3FCF_1F40)
        #expect(ServerColour.palette[ServerColour.slot(for: "repowire")] == (light: 0x1D5FBF, dark: 0x6EA8FF))
    }

    /// 4.5:1 on every surface of its theme: the doc's, and the app's own
    /// page and surfaces (dark page is black, surface #1C1C1E).
    @Test func everyColourReadsOnItsSurfaces() {
        let light: [UInt32] = [0xFFFFFF, 0xFCFBFA, 0xF7F6F3]
        let dark: [UInt32] = [0x0A0A09, 0x232220, 0x000000, 0x1C1C1E]
        for colour in ServerColour.palette {
            for surface in light { #expect(ServerColour.contrast(colour.light, surface) >= 4.5, "\(colour.light) on \(surface)") }
            for surface in dark { #expect(ServerColour.contrast(colour.dark, surface) >= 4.5, "\(colour.dark) on \(surface)") }
        }
    }
}
