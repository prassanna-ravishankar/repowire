package hub

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// linkedPane is a tmux on PATH whose one pane, %40, is in sessions, the first
// of them the one tmux names. It fills in whatever format it is asked for.
func linkedPane(t *testing.T, dir, path string, sessions ...string) {
	t.Helper()
	script := "#!/bin/sh\nfor format; do :; done\nprintf '%s\\n' \"$format\" | sed"
	for name, value := range map[string]string{
		"socket_path": service.TestDaemonSocket, "pane_id": "%40", "session_name": sessions[0], "window_id": "@1",
		"window_name": "work", "pane_current_path": path, "pane_pid": "900", "window_panes": "1", "start_time": "1",
		"window_linked_sessions_list": strings.Join(sessions, ","),
	} {
		script += " -e 's|#{" + name + "}|" + value + "|'"
	}
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// A window can be in several tmux sessions, and tmux then names the one last
// active. A pane keeps the circle it was in while its window is still in that
// session, whoever registers it, and with it its spawn's ownership; once the
// window has left that session, the one tmux names decides (#1543).
func TestALinkedWindowKeepsItsPanesCircle(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sessions []string
		want     string
	}{
		{"one session", []string{"1"}, "1"},
		{"linked into another", []string{"second", "1"}, "1"},
		{"a session group", []string{"1-7", "1"}, "1"},
		{"linked into a session that is no valid circle", []string{"Client #1: é", "1"}, "1"},
		{"a longer name is another session", []string{"second", "11", "1-7"}, "second"},
		{"its session is gone", []string{"second"}, "second"},
		{"its session is gone, two others", []string{"third", "second"}, "third"},
	} {
		for _, spawned := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: ", spawned"}[spawned], func(t *testing.T) {
				s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
				bin := t.TempDir()
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				own := service.NewFileOwnership("test-host", nil)
				s.h.WithSpawn(service.NewSpawnService(service.NewTmuxContainer(), own, nil, nil), s.h.reg, nil, "test-host", proto.CircleBoundarySession)
				s.h.spawn.proc = paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}}
				mux := http.NewServeMux()
				s.h.Routes(mux)
				linkedPane(t, bin, s.path, "1")
				id, epoch := s.registerOnPane(t, mux, "")
				peerID := string(id)
				if spawned {
					own.Record(service.OwnershipRecord{PaneID: "%40", Path: s.path, Backend: "claude-code", Circle: "1", Role: "agent",
						TmuxSession: "1:work", PeerID: &peerID})
				}
				linkedPane(t, bin, s.path, tc.sessions...)
				check := func(by string) {
					t.Helper()
					p, _ := s.h.reg.GetPeer(id)
					if p.Circle != tc.want || derefString(p.TmuxSession) != tc.want+":work" {
						t.Fatalf("after %s: circle %q, locator %q; want %s", by, p.Circle, derefString(p.TmuxSession), tc.want)
					}
					paneless := *p
					paneless.PaneID = nil // found by its identity instead
					for _, p := range []*proto.Peer{p, &paneless} {
						if v := own.ValidateForPeer(p); v.OK != (spawned && tc.want == "1") {
							t.Fatalf("after %s: ownership = %+v", by, v)
						}
					}
				}

				resp, conn := s.connect(t, "%40", 901, string(id), hookFields(&epoch))
				if resp["type"] != "connected" {
					t.Fatalf("reconnect = %v", resp)
				}
				check("a reconnect")
				_ = conn.Close(websocket.StatusNormalClosure, "")

				// A new SessionStart names the session tmux names now.
				pane, socket := "%40", service.TestDaemonSocket
				rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "work", Path: &s.path, PaneID: &pane, TmuxSocket: &socket,
					Backend: proto.AgentClaudeCode, Circle: &tc.sessions[0], PeerID: &peerID})
				var again RegisterResponse
				if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &again) != nil || again.PeerID != peerID {
					t.Fatalf("SessionStart = %d %s", rec.Code, rec.Body.String())
				}
				check("a SessionStart")
			})
		}
	}
}

// A restarted daemon holds no live peer for the pane: the circle its hook
// remembers says which session it was in (#1543).
func TestALinkedWindowKeepsItsPanesCircleAcrossADaemonRestart(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	s.h.WithSpawn(service.NewSpawnService(service.NewTmuxContainer(), service.NewFileOwnership("test-host", nil), nil, nil), s.h.reg, nil, "test-host", proto.CircleBoundarySession)
	s.h.spawn.proc = paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}}
	linkedPane(t, bin, s.path, "second", "1")
	resp, _ := s.connect(t, "%40", 901, "", hookFields(nil)) // the frame's circle is "1"
	if resp["type"] != "connected" {
		t.Fatalf("reconnect = %v", resp)
	}
	if p, ok := s.h.reg.GetPeerByPane(proto.PaneOf(service.TestDaemonSocket, "%40")); !ok || p.Circle != "1" {
		t.Fatalf("peer = %+v, want circle 1", p)
	}
}
