package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// killOn kills the fixture's peer over c and returns the status and body.
func killOn(t *testing.T, f *killProofFixture, c service.Container) (int, string) {
	t.Helper()
	srv, svc := newSpawnTestHubOn(t, f.reg, c)
	svc.Ownership().Record(service.OwnershipRecord{PaneID: f.pane, Path: f.peer.Path, Backend: string(proto.AgentClaudeCode),
		Circle: "1", Role: string(proto.RoleAgent), TmuxSession: "1:repowire"})
	resp := postSpawnJSON(t, srv, "/kill-peer", KillPeerRequest{PeerIdentifier: string(f.peer.PeerID)})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// Kill on a pane tmux answers for is exactly as on main (#1496): a live pane
// running the peer is stopped and the peer retired; a gone pane stops
// nothing and retires the peer. Both answer 200.
func TestKillOnAnAnsweredPaneIsAsOnMain(t *testing.T) {
	for name, live := range map[string]bool{"live pane": true, "gone pane": false} {
		t.Run(name, func(t *testing.T) {
			f := newKillProofFixture(t, nil)
			f.peer.AgentPID = &f.occupant
			f.reg.unregistered = nil
			if !live {
				delete(f.tmux.evidence, f.pane)
			}
			status, body := killOn(t, f, f.tmux)
			wantKilled := 0
			if live {
				wantKilled = 1
			}
			if status != http.StatusOK || len(f.tmux.killed) != wantKilled || len(f.reg.unregistered) != 1 {
				t.Fatalf("kill = %d %s, killed %v, unregistered %v", status, body, f.tmux.killed, f.reg.unregistered)
			}
		})
	}
}

// A pane tmux did not answer for is a retryable refusal: kill answers 503
// tmux_unavailable, stops nothing and keeps the peer (#1496).
func TestKillKeepsAPeerWhosePaneTmuxDidNotAnswerFor(t *testing.T) {
	f := newKillProofFixture(t, nil)
	f.peer.AgentPID = &f.occupant
	status, raw := killOn(t, f, func() *fakeTmux {
		f.tmux.unanswered = errors.New("tmux did not answer for %109: signal: killed")
		return f.tmux
	}())
	var body map[string]any
	_ = json.Unmarshal([]byte(raw), &body)
	if status != http.StatusServiceUnavailable || body["error"] != "tmux_unavailable" || body["pane_id"] != f.pane {
		t.Fatalf("kill = %d %v, want 503 tmux_unavailable for %s", status, body, f.pane)
	}
	if len(f.reg.unregistered) != 0 || len(f.reg.closed) != 0 || len(f.tmux.killed) != 0 {
		t.Fatalf("unregistered %v, closed %v, killed %v: the peer must stay and nothing stop", f.reg.unregistered, f.reg.closed, f.tmux.killed)
	}
	if hint, _ := body["hint"].(string); !strings.Contains(hint, "repowire peers unregister "+string(f.peer.PeerID)) {
		t.Fatalf("the refusal names no way out: %q", hint)
	}
}

// The way out the refusal names, for a peer whose agent is gone but whose
// pane tmux will not answer for: on the daemon that refused the kill,
// `repowire peers unregister` (DELETE /peers/{name}) closes the peer and
// touches no pane (#1496).
func TestUnregisterClosesAPeerKillCouldNotProve(t *testing.T) {
	ctx := context.Background()
	const sock = "/tmp/rw-own/sock"
	prev := service.LocalServerSocket
	service.LocalServerSocket = func() string { return sock }
	t.Cleanup(func() { service.LocalServerSocket = prev })
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	h := newTestHub(t)
	tmux := &fakeTmux{killOK: true, evidence: map[string]*service.PlaceEvidence{},
		unanswered: errors.New("tmux did not answer for %109: signal: killed")}
	svc := newHermeticSpawnService(t, tmux, service.NewFileOwnership("test-host", tmux.Probe),
		map[proto.AgentType]string{proto.AgentClaudeCode: "claude"}, []string{t.TempDir()})
	h.WithSpawn(svc, h.reg, service.NewAskTracker(0), "test-host", proto.CircleBoundarySession)
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	path, pane, socket := t.TempDir(), "%109", sock
	id, name, err := h.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "1", Backend: proto.AgentClaudeCode,
		Path: &path, Role: proto.RoleAgent, PaneID: &pane, TmuxSocket: &socket})
	if err != nil {
		t.Fatal(err)
	}
	resp := postSpawnJSON(t, srv, "/kill-peer", KillPeerRequest{PeerIdentifier: string(id)})
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), "repowire peers unregister "+string(id)) {
		t.Fatalf("kill = %d %s, want 503 naming unregister", resp.StatusCode, raw)
	}
	req, err := http.NewRequest(http.MethodDelete, srv.URL+"/peers/"+string(name), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unregister = %d %s", resp.StatusCode, raw)
	}
	if p, ok := h.reg.GetPeer(id); ok && p != nil {
		t.Fatalf("the peer is still registered: %+v", p)
	}
	if len(tmux.killed) != 0 {
		t.Fatalf("unregister touched a pane: %v", tmux.killed)
	}
}

// Restart refuses a peer whose pane tmux did not answer for, before it
// reserves or stops anything (#1496).
func TestRestartRefusesAPaneTmuxDidNotAnswerFor(t *testing.T) {
	f := newRestartFixture(t, map[proto.AgentType]string{proto.AgentClaudeCode: "claude"})
	f.rt.unreadable = errors.New("tmux did not answer for %10: signal: killed")
	f.rt.mu.Lock()
	f.rt.probes = 0
	f.rt.mu.Unlock()
	out := f.restart(t, RestartPeerRequest{})
	if out.Failed == nil || out.Failed.Reason != "tmux_unavailable" {
		t.Fatalf("failed = %+v", out.Failed)
	}
	if len(f.rt.created) != 0 || len(f.launchedCommands()) != 0 || len(f.rt.killed) != 0 {
		t.Fatal("nothing may be reserved, launched or stopped")
	}
	if f.rt.probes != 1 {
		t.Fatalf("restart read the unanswering place %d times, want once (the proof's)", f.rt.probes)
	}
	if lk := out.Failed.LastKnown; lk.OldPaneExists != nil {
		t.Fatalf("old_pane_exists = %v, want unknown (null)", *lk.OldPaneExists)
	}
}

// A definitive refusal (the pane is on another tmux server) stands as it is:
// a pane read that gets no answer cannot turn it into a retry (#1496 review).
func TestRestartKeepsADefinitiveRefusal(t *testing.T) {
	f := newRestartFixture(t, map[proto.AgentType]string{proto.AgentClaudeCode: "claude"})
	other := "/nonexistent-repowire-test/other/tmux-0/default"
	f.peer.TmuxSocket = &other
	f.rt.unreadable = errors.New("tmux did not answer for %10: signal: killed")
	out := f.restart(t, RestartPeerRequest{})
	if out.Failed == nil || out.Failed.Reason != "foreign_tmux_server" {
		t.Fatalf("failed = %+v, want the foreign server refusal", out.Failed)
	}
}

// Restart's wait for the old pane to go ends only on its own server's word
// that it is gone: a server that stops answering after the kill-pane leaves
// the wait to its bound, and nothing is launched (#1496).
func TestRestartNeverLaunchesOnAPaneThatStoppedAnswering(t *testing.T) {
	f := newRestartFixture(t, map[proto.AgentType]string{proto.AgentClaudeCode: "claude"})
	f.peer.AgentPID = nil // no recorded pid (as codex app-server peers): the old pane itself is waited on
	f.rt.mu.Lock()
	f.rt.silentStop = true
	f.rt.mu.Unlock()
	out := f.restart(t, RestartPeerRequest{})
	f.rt.mu.Lock()
	killed := append([]string(nil), f.rt.killed...)
	f.rt.mu.Unlock()
	if len(killed) == 0 {
		t.Fatalf("the old pane was never stopped, so its wait was not reached: %+v", out.Failed)
	}
	if out.Outcome == "restarted" || len(f.launchedCommands()) != 0 {
		t.Fatalf("restart launched after tmux stopped answering: outcome %q launched %v", out.Outcome, f.launchedCommands())
	}
	if out.Failed == nil || out.Failed.Stage != restartStageWait || out.Failed.Reason != "exit_unconfirmed" {
		t.Fatalf("failed = %+v, want the wait stage, its exit unconfirmed", out.Failed)
	}
	if lk := out.Failed.LastKnown; lk.OldPaneExists != nil || lk.NewPaneExists != nil {
		t.Fatalf("last_known = %+v, want both panes unknown (null) once tmux stopped answering", lk)
	}
}

// Kill asks a silent pane its ownership record names once: the adoption's
// non-answer is remembered for the proof, so a silent tmux costs one bounded
// wait, not two (#1510). A live pane is still killed.
func TestKillReadsAnOwnedPaneOnce(t *testing.T) {
	for name, silent := range map[string]bool{"silent tmux": true, "live pane": false} {
		t.Run(name, func(t *testing.T) {
			f := newKillProofFixture(t, nil)
			f.peer.AgentPID = &f.occupant
			f.reg.unregistered = nil
			if silent {
				f.tmux.unanswered = errors.New("tmux did not answer for %109: signal: killed")
			}
			status, body := killOn(t, f, f.tmux)
			if !silent {
				if status != http.StatusOK || len(f.tmux.killed) != 1 {
					t.Fatalf("kill = %d %s, killed %v", status, body, f.tmux.killed)
				}
				return
			}
			if status != http.StatusServiceUnavailable {
				t.Fatalf("kill = %d %s, want 503", status, body)
			}
			if n := f.tmux.probes.Load(); n != 1 {
				t.Fatalf("kill asked the silent pane %d times, want once", n)
			}
		})
	}
}

// Restart, too, reads a silent pane its ownership record names once: the
// adoption's non-answer decides the proof (#1510).
func TestRestartReadsAnOwnedSilentPaneOnce(t *testing.T) {
	f := newRestartFixture(t, map[proto.AgentType]string{proto.AgentClaudeCode: "claude"})
	owner := string(f.peer.PeerID)
	f.h.spawn.svc.Ownership().Record(service.OwnershipRecord{PaneID: restartOldPane, PeerID: &owner, Machine: "test-host", Path: f.peer.Path,
		Backend: string(proto.AgentClaudeCode), Circle: "mesh", Role: string(proto.RoleAgent), TmuxSession: "mesh:work"})
	f.rt.unreadable = errors.New("tmux did not answer for %10: signal: killed")
	f.rt.mu.Lock()
	f.rt.probes = 0
	f.rt.mu.Unlock()
	out := f.restart(t, RestartPeerRequest{})
	if out.Failed == nil || out.Failed.Reason != "tmux_unavailable" {
		t.Fatalf("failed = %+v", out.Failed)
	}
	f.rt.mu.Lock()
	n := f.rt.probes
	f.rt.mu.Unlock()
	if n != 1 {
		t.Fatalf("restart read the silent pane %d times, want once", n)
	}
}
