package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Hooks before #1399 named a pane's files by its bare number
// (ws-hook-<N>.meta.json, ...). Nothing reads them as proof: a bare number
// names a pane on any tmux server. They are read only to explain a refusal.

// legacyPaneNumber is the bare number a pre-#1399 hook named paneID's files
// by, or "" for a pane id that has none.
func legacyPaneNumber(paneID string) string {
	n := strings.TrimPrefix(paneID, "%")
	if n == "" || strings.Trim(n, "0123456789") != "" {
		return ""
	}
	return n
}

// LegacyPaneOwner is the peer_id a pre-#1399 hook recorded for the pane
// numbered like paneID, or "". It is not proof that the peer owns the pane;
// it only says why a pane has no current metadata.
func LegacyPaneOwner(paneID string) string {
	n := legacyPaneNumber(paneID)
	if n == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(paneLogsDir(), "ws-hook-"+n+".meta.json"))
	if err != nil {
		return ""
	}
	var meta map[string]any
	if json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	return stringValue(meta, "peer_id")
}
