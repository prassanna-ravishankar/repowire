package hub

import (
	"encoding/json"
	"net/http"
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
