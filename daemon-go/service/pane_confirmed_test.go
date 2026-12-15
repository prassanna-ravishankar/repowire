package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
)

// Keep this package's fixed-pane fixture in a different owned HOME from hub's.
// Validate HOME before the hook helper's MkdirAll, then use the captured path.
func ownedConfirmedPaneMetadataPath(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	resolved, err := os.UserHomeDir()
	if err != nil || resolved != home {
		t.Fatalf("owned HOME not resolved: %q %v", resolved, err)
	}
	want := filepath.Join(home, ".cache", "repowire", "logs", "ws-hook-"+proto.PaneToken(LocalPane("%29"))+".meta.json")
	path := hooks.WSHookMetaPath(LocalPane("%29"))
	rel, err := filepath.Rel(home, path)
	if err != nil || path != want || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("pane metadata escaped owned HOME: path=%q relative=%q err=%v", path, rel, err)
	}
	t.Logf("owned pane fixture HOME=%q metadata=%q", home, path)
	return path
}

func writePaneMeta(t *testing.T, path string, meta map[string]any) {
	t.Helper()
	// The file names its own pane, as a hook writes it (#1399).
	meta["tmux_socket"], meta["pane_id"] = LocalPane("%29").Socket, "%29"
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPaneConfirmedPeerNeedsTheSameProcess(t *testing.T) {
	metaPath := ownedConfirmedPaneMetadataPath(t)
	pid := os.Getpid()
	started, ok := hooks.ProcessStartTime(pid)
	if !ok {
		t.Skip("ps cannot read this process's start time")
	}
	cases := []struct {
		name string
		meta map[string]any
		want string
	}{
		{"same pid and start time", map[string]any{"peer_id": "repow-1-latest", "agent_pid": pid, "agent_started": started}, "repow-1-latest"},
		{"metadata from before start times were recorded", map[string]any{"peer_id": "repow-1-latest", "agent_pid": pid}, "repow-1-latest"},
		{"a recycled pid", map[string]any{"peer_id": "repow-1-latest", "agent_pid": pid, "agent_started": "Thu Jan  1 00:00:00 1970"}, ""},
		{"another process", map[string]any{"peer_id": "repow-1-latest", "agent_pid": pid + 1}, ""},
		{"no identity recorded", map[string]any{"agent_pid": pid, "agent_started": started}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writePaneMeta(t, metaPath, tc.meta)
			got, ok := PaneConfirmedPeer(LocalPane("%29"), pid)
			if string(got) != tc.want || ok != (tc.want != "") {
				t.Fatalf("PaneConfirmedPeer = %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
	// Legacy metadata (no agent_started) written before this process started
	// describes an earlier process that had the same pane id and pid: a tmux
	// server restart reuses pane ids.
	writePaneMeta(t, metaPath, map[string]any{"peer_id": "repow-1-dead", "agent_pid": pid})
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(metaPath, old, old); err != nil {
		t.Fatal(err)
	}
	if got, ok := PaneConfirmedPeer(LocalPane("%29"), pid); ok {
		t.Fatalf("legacy metadata older than the process adopted %q", got)
	}
}
