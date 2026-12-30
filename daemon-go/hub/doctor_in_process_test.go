package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// The doctor holds a peer to having a WebSocket only when it has one to
// have: the human lives in the daemon and never connects, so it is not
// ONLINE_BUT_NO_WS, while an agent online with no socket still is.
func TestDoctorDoesNotHoldTheHumanToASocket(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // spawn ownership is per HOME: never the live one
	host, _ := os.Hostname()
	path, pane := t.TempDir(), "%71"
	// An agent whose pane is alive stays online through lazy repair with no
	// socket: the case ONLINE_BUT_NO_WS names.
	tmux := &fakeTmux{evidence: map[string]*service.PlaceEvidence{pane: {PlaceID: pane, Label: "mesh:work", CurrentPath: path}}}
	h := newTestHub(t)
	h.reg.WithReconciliation(nil, nil, paneAlive{}, 0, 0)
	h.WithSpawn(service.NewSpawnService(tmux, service.NewFileOwnership(host, tmux.Probe), nil, nil), nil, nil, host, proto.CircleBoundarySession)
	mux := http.NewServeMux()
	h.Routes(mux)
	ctx := context.Background()
	human, _, err := service.RegisterHumanPeer(ctx, h.reg, "human", host)
	if err != nil {
		t.Fatal(err)
	}
	circle := "mesh"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "worker", Path: &path, PaneID: &pane, TmuxSocket: daemonSocket(), Backend: proto.AgentClaudeCode, Circle: &circle})
	var registered RegisterResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &registered) != nil {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	agent := proto.PeerID(registered.PeerID)
	if err := h.reg.UpdateStatus(ctx, agent, proto.StatusOnline); err != nil {
		t.Fatal(err)
	}
	codes := func(id proto.PeerID) map[string]bool {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/peers/"+string(id)+"/doctor", nil))
		var report struct {
			Status         string              `json:"status"`
			Contradictions []map[string]string `json:"contradictions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil || report.Status != string(proto.StatusOnline) {
			t.Fatalf("doctor %s: %d %s", id, rec.Code, rec.Body.String())
		}
		out := map[string]bool{}
		for _, c := range report.Contradictions {
			out[c["code"]] = true
		}
		return out
	}
	if got := codes(human); got["ONLINE_BUT_NO_WS"] {
		t.Fatalf("the human's doctor = %v, want no ONLINE_BUT_NO_WS", got)
	}
	if got := codes(agent); !got["ONLINE_BUT_NO_WS"] {
		t.Fatalf("an agent online with no socket = %v, want ONLINE_BUT_NO_WS", got)
	}

	// A pane tmux did not answer for reads unknown: neither present nor
	// PANE_MISSING (#1496). Its own server's word that it is gone is missing.
	paneReport := func() map[string]any {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/peers/"+string(agent)+"/doctor", nil))
		var report map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &report)
		return report
	}
	tmux.unanswered = errors.New("tmux did not answer: signal: killed")
	if report := paneReport(); report["tmux_server"] != nil || report["tmux_pane_exists"] != nil || report["tmux_error"] == nil {
		t.Fatalf("unanswered pane: %+v", report)
	}
	if got := codes(agent); got["PANE_MISSING"] {
		t.Fatalf("a pane tmux did not answer for reads missing: %v", got)
	}
	tmux.unanswered = nil

	// While the daemon's own server is not identified, the pane's server is
	// unknown: not "other", not missing, and the report says why (#1513).
	prevSocket, prevUnread := service.LocalServerSocket, service.LocalServerUnread
	t.Cleanup(func() { service.LocalServerSocket, service.LocalServerUnread = prevSocket, prevUnread })
	service.LocalServerSocket = func() string { return "" }
	service.LocalServerUnread = func() error { return errors.New("tmux timed out") }
	report := paneReport()
	if _, said := report["tmux_server"]; !said || report["tmux_server"] != nil || report["tmux_pane_exists"] != nil ||
		!strings.Contains(fmt.Sprint(report["tmux_error"]), "not identified: tmux timed out") {
		t.Fatalf("own server unidentified: %+v", report)
	}
	if got := codes(agent); got["PANE_MISSING"] {
		t.Fatalf("own server unidentified reads missing: %v", got)
	}
	// Identified as another server than the pane's: the pane is on another.
	service.LocalServerSocket = func() string { return "/nonexistent-repowire-test/elsewhere/default" }
	if report := paneReport(); report["tmux_server"] != "other" || report["tmux_error"] != nil {
		t.Fatalf("own server identified elsewhere: %+v", report)
	}
	service.LocalServerSocket, service.LocalServerUnread = prevSocket, prevUnread

	delete(tmux.evidence, pane)
	if got := codes(agent); !got["PANE_MISSING"] {
		t.Fatalf("a pane its server says is gone = %v, want PANE_MISSING", got)
	}
}

// paneAlive is lazy repair's runtime evidence: every pane is alive.
type paneAlive struct{}

func (paneAlive) HasRuntimeEvidence(*proto.Peer) (bool, error) { return true, nil }
