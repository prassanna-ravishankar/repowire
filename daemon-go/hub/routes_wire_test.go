package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// The operator wire routes answer JSON without message text. (The wire MCP
// tools for an orchestrator went with the legacy names, #1113.)
func TestWireViewAuthorizationAndEnvelope(t *testing.T) {
	ctx := context.Background()
	h, reg := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, AllowUnauthenticatedLocalhost: true})
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	h.store = store
	t.Cleanup(h.CloseBackground) // runs before the store's own cleanup (#1099)
	h.WithWire(service.NewWire(service.NewAskTracker(0), store, reg, store, config.Defaults().Wire.Stuck))
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	register := func(circle string, role proto.PeerRole, thread string) (proto.PeerID, map[string]string) {
		path := "/work/" + thread
		id, name, err := reg.AllocateAndRegister(ctx, peer.AllocateParams{
			Circle: circle, Backend: proto.AgentCodex, Role: role, Path: &path,
			Metadata: map[string]any{"runtime_session_id": thread},
		})
		if err != nil {
			t.Fatal(err)
		}
		cert, err := store.MintBirthCertificate(ctx, string(id), string(name), "codex", &path, &thread, nil, nil, nil, nil, 0, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return id, map[string]string{"X-Repowire-Peer": string(id), "X-Repowire-Identity-Proof": cert.Nonce}
	}
	asker, _ := register("dev", proto.RoleAgent, "asker")
	holder, _ := register("other", proto.RoleAgent, "holder")
	if err := store.RecordTrace(ctx, "ask-wire1", "ask", "created", "", "ask-wire1", string(holder), string(asker), map[string]any{"text": "SECRET-ASK"}); err != nil {
		t.Fatal(err)
	}

	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	status, body := get("/wire/threads?kind=ask")
	var page service.WirePage
	if status != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil || len(page.Threads) != 1 || strings.Contains(body, "SECRET") {
		t.Fatalf("GET /wire/threads: %d %s", status, body)
	}
	if status, _ := get("/wire/threads/ask-wire1"); status != http.StatusOK {
		t.Fatalf("GET thread: %d", status)
	}
	if status, _ := get("/wire/threads/ask-missing"); status != http.StatusNotFound {
		t.Fatalf("missing thread: %d", status)
	}
	if status, _ := get("/wire/threads?cursor=bogus"); status != http.StatusUnprocessableEntity {
		t.Fatalf("bad cursor: %d", status)
	}
	if status, _ := get("/wire/threads?since=soon"); status != http.StatusUnprocessableEntity {
		t.Fatalf("bad since: %d", status)
	}
}
