package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/repowire/repowire/daemon-go/birthcert"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// A runtime the daemon started itself (an ACP agent) has no hook to register
// it. The daemon issues its certificate, bound to the agent's pid and path,
// and the agent's MCP shim, found by its parent pid, proves the peer with it
// through the same route a hook-registered shim uses.
func TestADaemonIssuedCertificateProvesItsAgentsShim(t *testing.T) {
	s := newInboxStack(t)
	t.Cleanup(s.h.CloseBackground) // before the store closes (#1099)
	// After the stack: the first TempDir registers the temp root's removal,
	// which must run after the stack's own cleanup checks.
	t.Setenv("HOME", t.TempDir())
	mux := http.NewServeMux()
	s.h.registerPeerLifecycleRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	const pid, path = 4242, "/work/agy"
	where := path
	id, _, err := s.h.reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
		Circle: "default", Backend: "antigravity", Role: proto.RoleAgent, Path: &where,
		Metadata: map[string]any{"runtime_session_id": "agy-session-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	agy, _ := s.h.reg.GetPeer(id)
	if _, err := service.IssueBirthCertificate(context.Background(), s.store, agy, path, "agy-session-1", pid); err != nil {
		t.Fatal(err)
	}
	found := birthcert.ForPID("antigravity", pid)
	if len(found) != 1 {
		t.Fatalf("certificates for pid %d: %v", pid, found)
	}
	validate := func(pid int, path string) *http.Response {
		return postJSON(t, srv.URL+"/peers/identity/validate", map[string]any{
			"birth_certificate": found[0], "backend": "antigravity", "path": path, "agent_pid": pid,
		})
	}
	resp := validate(pid, path)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("validate: %d %v", resp.StatusCode, decodeBody(t, resp))
	}
	if got := decodeBody(t, resp)["peer_id"]; got != string(agy.PeerID) {
		t.Fatalf("proved %v, want %s", got, agy.PeerID)
	}
	if resp := validate(pid+1, path); resp.StatusCode != http.StatusConflict {
		t.Fatalf("another process: %d, want 409", resp.StatusCode)
	}
	if resp := validate(pid, "/work/other"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("another path: %d, want 409", resp.StatusCode)
	}
	if found := birthcert.ForPID("antigravity", pid+1); len(found) != 0 {
		t.Fatalf("pid %d sees %v", pid+1, found)
	}
}
