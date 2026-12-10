package service

import "testing"

func TestRuntimeName(t *testing.T) {
	for id, want := range map[string]string{"claude-code": "Claude Code", "codex": "Codex", "opencode": "OpenCode", "pi": "Pi", "antigravity": "Antigravity", "gemini-cli": "gemini-cli", "": ""} {
		if got := RuntimeName(id); got != want {
			t.Errorf("RuntimeName(%q) = %q, want %q", id, got, want)
		}
	}
}
