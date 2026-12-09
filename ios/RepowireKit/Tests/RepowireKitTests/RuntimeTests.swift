import Testing

@testable import RepowireKit

struct RuntimeTests {
    static let cases = [
        ("claude-code", "Claude Code"), ("codex", "Codex"), ("opencode", "OpenCode"), ("pi", "Pi"), ("antigravity", "Antigravity"),
        ("gemini-cli", "gemini-cli"),
    ]

    @Test(arguments: cases)
    func eachIdReadsAsItsName(id: String, name: String) {
        #expect(Runtime.name(id) == name)
    }
}
