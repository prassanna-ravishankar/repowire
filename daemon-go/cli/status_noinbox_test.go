package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// status names each live hooks-only session and how to give it an inbox.
func TestStatusListsHooksOnlySessions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{
			map[string]any{"display_name": "old-claude", "backend": "claude-code", "status": "online", "metadata": map[string]any{"capabilities": []any{"delivery_receipts"}}},
			map[string]any{"display_name": "old-codex", "backend": "codex", "status": "busy", "metadata": map[string]any{"capabilities": []any{"delivery_receipts"}}},
			map[string]any{"display_name": "new-claude", "backend": "claude-code", "status": "online", "metadata": map[string]any{"capabilities": []any{"delivery_receipts", "runtime_inbox"}}},
			map[string]any{"display_name": "plugin", "backend": "opencode", "status": "online"},
			map[string]any{"display_name": "gone", "backend": "codex", "status": "offline", "metadata": map[string]any{"capabilities": []any{"delivery_receipts"}}},
		}})
	}))
	defer server.Close()
	out := captureStdout(t, func() { printNoInboxPeers(&client{base: server.URL, http: server.Client()}) })
	want := []string{
		"hooks-only: old-claude gets mail only at its turn end (no native inbox; upgrade Claude Code to 2.1.224 or newer)",
		"hooks-only: old-codex gets mail only at its turn end (no native inbox; turn on the Codex App Server (repowire setup))",
	}
	if got := strings.TrimSpace(out); got != strings.Join(want, "\n") {
		t.Fatalf("status lines:\n%s", got)
	}
}
