package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// Hook metadata uses HOME, not REPOWIRE_CACHE_DIR. Prove the owned root
// before WSHookMetaPath (which creates its directory), then capture one path
// for every fixture mutation. This helper is only for the fixed pane-29 tests.
func ownedPane29MetadataPath(t *testing.T) string {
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
	want := filepath.Join(home, ".cache", "repowire", "logs", "ws-hook-"+proto.PaneToken(service.LocalPane("%29"))+".meta.json")
	path := hooks.WSHookMetaPath(service.LocalPane("%29"))
	rel, err := filepath.Rel(home, path)
	if err != nil || path != want || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("pane metadata escaped owned HOME: path=%q relative=%q err=%v", path, rel, err)
	}
	t.Logf("owned pane fixture HOME=%q metadata=%q", home, path)
	return path
}

// The 2026-11-25 rollout: the pane's hook was started as repow-1-e9cb2c1d and
// still claimed it, while the pane metadata it rewrites on every connect named
// the identity it last confirmed for the same agent pid.
func TestPaneBackedConnectClaimsTheConfirmedIdentity(t *testing.T) {
	metaPath := ownedPane29MetadataPath(t)
	pid := os.Getpid()
	raw, _ := json.Marshal(map[string]any{"peer_id": "repow-1-05ee4cfe", "agent_pid": pid, "tmux_socket": service.TestDaemonSocket, "pane_id": "%29"})
	if err := os.WriteFile(metaPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	pane, socket, stale := "%29", service.TestDaemonSocket, proto.PeerID("repow-1-e9cb2c1d")
	other := pid + 1

	if got := paneConfirmedClaim(&pane, &socket, &pid, &stale); got == nil || *got != "repow-1-05ee4cfe" {
		t.Fatalf("claim = %v; want the pane's confirmed identity", got)
	}
	if got := paneConfirmedClaim(&pane, &socket, &pid, nil); got == nil || *got != "repow-1-05ee4cfe" {
		t.Fatalf("claimless connect = %v; want the pane's confirmed identity", got)
	}
	if got := paneConfirmedClaim(&pane, &socket, &other, &stale); got != &stale {
		t.Fatalf("another process = %v; want the frame's own claim", got)
	}
	if got := paneConfirmedClaim(nil, &socket, &pid, &stale); got != &stale {
		t.Fatalf("pane-less = %v; want the frame's own claim", got)
	}
}

// mappedStore is a registry store that starts with durable mappings, as after
// a daemon restart.
type mappedStore struct {
	memStore
	mappings []*proto.SessionMapping
}

func (s mappedStore) LoadMappings(context.Context) ([]*proto.SessionMapping, error) {
	return s.mappings, nil
}

type liveSet map[int]bool

func (l liveSet) PIDAlive(pid int) bool { return l[pid] }

// End to end through HandleWS after a restart: the hook's frame still claims
// the id it was started with, the pane metadata names the identity it last
// confirmed for the same agent, and the connect lands on that identity rather
// than on the mapping that holds the folder name.
func TestRestartedDaemonReconnectsAPaneUnderItsLatestIdentity(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	metaPath := ownedPane29MetadataPath(t)
	path, pane, pid := t.TempDir(), "%29", os.Getpid()
	mapping := func(id, name string, agentPID int) *proto.SessionMapping {
		return &proto.SessionMapping{SessionID: proto.PeerID(id), DisplayName: proto.DisplayName(name), Circle: "1",
			Backend: proto.AgentClaudeCode, Path: &path, Role: proto.RoleAgent, UpdatedAt: time.Now().UTC(), AgentPID: &agentPID}
	}
	store := mappedStore{mappings: []*proto.SessionMapping{
		mapping("repow-1-01abdd10", baseName(path)+"-claude-code", 500),
		mapping("repow-1-05ee4cfe", baseName(path)+"-2-claude-code", pid),
	}}

	for _, tc := range []struct {
		name string
		meta map[string]any
		want proto.PeerID
	}{
		{"metadata names the latest identity", map[string]any{"peer_id": "repow-1-05ee4cfe", "agent_pid": pid, "tmux_socket": service.TestDaemonSocket, "pane_id": pane}, "repow-1-05ee4cfe"},
		{"without metadata the stale claim falls to name reclaim", nil, "repow-1-01abdd10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(metaPath)
			if tc.meta != nil {
				raw, _ := json.Marshal(tc.meta)
				if err := os.WriteFile(metaPath, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			transport := service.NewWebSocketTransport()
			reg, err := peer.NewRegistry(context.Background(), store, liveSet{pid: true}, transport)
			if err != nil {
				t.Fatal(err)
			}
			h := NewHubWithTransport(reg, transport, "")
			tmux := &fakeTmux{evidence: map[string]*service.TmuxPaneEvidence{pane: {PaneID: pane, SessionName: "1", TmuxSession: "1:work", CurrentPath: path, PanePID: "900"}}}
			h.WithSpawn(service.NewSpawnService(tmux, service.NewFileOwnership("test-host", tmux.Probe), nil, nil), reg, nil, "test-host", proto.CircleBoundarySession)
			h.spawn.proc = paneProcs{alive: map[int]bool{pid: true}, root: map[int]int{pid: 900}} // the agent runs in its pane (#1200)
			srv := httptest.NewServer(http.HandlerFunc(h.HandleWS))
			defer srv.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			if err := wsjson.Write(ctx, conn, map[string]any{"type": "connect", "display_name": "repowire-4-claude-code", "circle": "1",
				"backend": "claude-code", "path": path, "pane_id": pane, "tmux_socket": service.TestDaemonSocket, "peer_id": "repow-1-e9cb2c1d", "agent_pid": pid}); err != nil {
				t.Fatal(err)
			}
			var resp map[string]any
			if err := wsjson.Read(ctx, conn, &resp); err != nil {
				t.Fatal(err)
			}
			if resp["type"] != "connected" || proto.PeerID(fmt.Sprint(resp["session_id"])) != tc.want {
				t.Fatalf("connect = %v; want %s", resp, tc.want)
			}
		})
	}
}

func baseName(path string) string { return filepath.Base(path) }
