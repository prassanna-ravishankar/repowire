package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A peer registered on this daemon is on this machine as the daemon names
// it (daemon.machine_name, #1403), not as its hostname.
func TestAPeerIsOnTheMachineAsTheDaemonNamesIt(t *testing.T) {
	h := newTestHub(t).WithMachine("desk-2")
	mux := http.NewServeMux()
	h.Routes(mux)
	path, circle := "/w/named", "c"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "named", Path: &path, Backend: proto.AgentClaudeCode, Circle: &circle})
	var registered RegisterResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &registered) != nil {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	if p, ok := h.reg.GetPeer(proto.PeerID(registered.PeerID)); !ok || p.Machine != "desk-2" {
		t.Fatalf("peer machine = %+v", p)
	}
}

// /health carries the config load's warnings, so a setting the daemon
// ignored (an unusable machine_name) is visible without its startup log.
func TestHealthReportsConfigWarnings(t *testing.T) {
	warning := "config: daemon.machine_name is ignored, and the machine keeps the name it ran as: it is not a valid machine name"
	h := newTestHub(t).WithConfigWarnings([]string{warning})
	mux := http.NewServeMux()
	h.Routes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	var health struct {
		Status         string   `json:"status"`
		ConfigWarnings []string `json:"config_warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil || health.Status != "ok" || len(health.ConfigWarnings) != 1 || health.ConfigWarnings[0] != warning {
		t.Fatalf("health = %s", rec.Body.String())
	}
}
