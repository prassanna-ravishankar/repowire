package hub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// conclusiveTmux is fakeTmux with the tmux plug's conclusive probe: the
// evidence Probe gives, or unreadable when set (tmux gave no answer).
type conclusiveTmux struct {
	*fakeTmux
	unreadable error
}

func (c *conclusiveTmux) ProbeConclusive(pane proto.Pane) (*service.PlaceEvidence, error) {
	if c.unreadable != nil {
		return nil, c.unreadable
	}
	return c.evidence[pane.ID], nil
}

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
// running the peer is stopped, a gone pane retires the peer, with the same
// answer and the same stops whether the plug's probe is conclusive or not.
func TestKillOnAnAnsweredPaneIsAsOnMain(t *testing.T) {
	for name, live := range map[string]bool{"live pane": true, "gone pane": false} {
		t.Run(name, func(t *testing.T) {
			run := func(conclusive bool) (int, string, []string, []string) {
				f := newKillProofFixture(t, nil)
				f.peer.AgentPID = &f.occupant
				f.reg.unregistered = nil
				if !live {
					delete(f.tmux.evidence, f.pane)
				}
				var c service.Container = f.tmux
				if conclusive {
					c = &conclusiveTmux{fakeTmux: f.tmux}
				}
				status, body := killOn(t, f, c)
				return status, body, f.tmux.killed, f.reg.unregistered
			}
			mainStatus, mainBody, mainKilled, mainGone := run(false)
			status, body, killed, gone := run(true)
			if status != mainStatus || body != mainBody || len(killed) != len(mainKilled) || len(gone) != len(mainGone) {
				t.Fatalf("conclusive: %d %s killed %v unregistered %v\nmain: %d %s killed %v unregistered %v",
					status, body, killed, gone, mainStatus, mainBody, mainKilled, mainGone)
			}
			if live && len(killed) != 1 {
				t.Fatalf("a live pane running the peer was not stopped: %v", killed)
			}
		})
	}
}

// A pane tmux did not answer for is a retryable refusal: kill answers 503
// tmux_unavailable, stops nothing and keeps the peer (#1496).
func TestKillKeepsAPeerWhosePaneTmuxDidNotAnswerFor(t *testing.T) {
	f := newKillProofFixture(t, nil)
	f.peer.AgentPID = &f.occupant
	status, raw := killOn(t, f, &conclusiveTmux{fakeTmux: f.tmux, unreadable: errors.New("tmux did not answer for %109: signal: killed")})
	var body map[string]any
	_ = json.Unmarshal([]byte(raw), &body)
	if status != http.StatusServiceUnavailable || body["error"] != "tmux_unavailable" || body["pane_id"] != f.pane {
		t.Fatalf("kill = %d %v, want 503 tmux_unavailable for %s", status, body, f.pane)
	}
	if len(f.reg.unregistered) != 0 || len(f.reg.closed) != 0 || len(f.tmux.killed) != 0 {
		t.Fatalf("unregistered %v, closed %v, killed %v: the peer must stay and nothing stop", f.reg.unregistered, f.reg.closed, f.tmux.killed)
	}
}

// Restart refuses a peer whose pane tmux did not answer for, before it
// reserves or stops anything (#1496).
func TestRestartRefusesAPaneTmuxDidNotAnswerFor(t *testing.T) {
	f := newRestartFixture(t, map[proto.AgentType]string{proto.AgentClaudeCode: "claude"})
	f.rt.unreadable = errors.New("tmux did not answer for %10: signal: killed")
	out := f.restart(t, RestartPeerRequest{})
	if out.Failed == nil || out.Failed.Reason != "tmux_unavailable" {
		t.Fatalf("failed = %+v", out.Failed)
	}
	if len(f.rt.created) != 0 || len(f.launchedCommands()) != 0 || len(f.rt.killed) != 0 {
		t.Fatal("nothing may be reserved, launched or stopped")
	}
}
