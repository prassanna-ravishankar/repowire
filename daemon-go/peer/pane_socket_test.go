package peer

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// registerPane registers a peer on pane id in socket's server ("" = a client
// that sends no socket), with a dead agent so a later claimant may displace it.
func registerPane(t *testing.T, r *Registry, path, socket, id string, pid int) proto.PeerID {
	t.Helper()
	params := AllocateParams{Circle: "c", Backend: proto.AgentClaudeCode, Path: ptr(path), Machine: "m",
		Role: proto.RoleAgent, PaneID: ptr(id), AgentPID: ptr(pid)}
	if socket != "" {
		params.TmuxSocket = ptr(socket)
	}
	pid2, _, err := r.AllocateAndRegister(context.Background(), params)
	if err != nil {
		t.Fatalf("register %s: %v", path, err)
	}
	return pid2
}

func holdsPane(t *testing.T, r *Registry, id proto.PeerID, pane string) bool {
	t.Helper()
	p, ok := r.GetPeer(id)
	return ok && p.PaneID != nil && *p.PaneID == pane
}

// Two tmux servers each have a %3: registering the second does not release
// the first, and each lookup finds its own (#1033).
func TestPaneInAnotherServerIsAnotherPane(t *testing.T) {
	r, _ := newRegistryWith(t, noTransport(), fakeLive{alive: map[int]bool{}})
	a := registerPane(t, r, "/w/a", "/srv/a", "%3", 1001)
	b := registerPane(t, r, "/w/b", "/srv/b", "%3", 1002)
	if !holdsPane(t, r, a, "%3") || !holdsPane(t, r, b, "%3") {
		t.Fatal("a pane of another server displaced its namesake")
	}
	for socket, want := range map[string]proto.PeerID{"/srv/a": a, "/srv/b": b} {
		p, ok := r.GetPeerByPane(proto.Pane{Socket: socket, ID: "%3"})
		if !ok || p.PeerID != want {
			t.Errorf("lookup in %s found %v, want %s", socket, p, want)
		}
	}
	if _, ok := r.GetPeerByPane(proto.Pane{Socket: "/srv/c", ID: "%3"}); ok {
		t.Error("a third server's %3 matched a peer")
	}
}

// The same server is still one pane, however its socket is spelled.
func TestSameServerSocketSpellingsDisplace(t *testing.T) {
	realDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "tmp")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	r, _ := newRegistryWith(t, noTransport(), fakeLive{alive: map[int]bool{}})
	a := registerPane(t, r, "/w/a", filepath.Join(link, "default"), "%3", 1001)
	b := registerPane(t, r, "/w/b", filepath.Join(realDir, "default"), "%3", 1002)
	if holdsPane(t, r, a, "%3") {
		t.Fatal("a symlinked spelling of the same server did not release the dead holder")
	}
	if !holdsPane(t, r, b, "%3") {
		t.Fatal("claimant lost its pane")
	}
	if p, _ := r.GetPeer(b); p.TmuxSocket == nil || *p.TmuxSocket != proto.CanonicalSocket(filepath.Join(realDir, "default")) {
		t.Fatalf("socket not stored canonical: %v", p.TmuxSocket)
	}
}

// A peer from a hook that sends no socket still matches by id alone (the
// lenient rule), and the daemon logs that once per peer.
func TestUnknownSocketMatchesByIDAndLogsOnce(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	r, _ := newRegistryWith(t, noTransport(), fakeLive{alive: map[int]bool{}})
	legacy := registerPane(t, r, "/w/old", "", "%3", 1001)
	for range 3 {
		if p, ok := r.GetPeerByPane(proto.Pane{Socket: "/srv/a", ID: "%3"}); !ok || p.PeerID != legacy {
			t.Fatalf("legacy peer not found by id: %v", p)
		}
	}
	if n := strings.Count(buf.String(), "legacy pane rule"); n != 1 {
		t.Fatalf("legacy match logged %d times, want once:\n%s", n, buf.String())
	}
	// Its pane is still claimable from a socket-aware hook.
	claimant := registerPane(t, r, "/w/new", "/srv/a", "%3", 1002)
	if holdsPane(t, r, legacy, "%3") || !holdsPane(t, r, claimant, "%3") {
		t.Fatal("a socket-aware claimant did not take the legacy peer's pane")
	}
}

// An exact match wins over a peer matched without a socket.
func TestPaneLookupPrefersExactSocket(t *testing.T) {
	r, _ := newRegistryWith(t, noTransport(), fakeLive{alive: map[int]bool{1001: true, 1002: true}})
	exact := registerPane(t, r, "/w/b", "/srv/b", "%3", 1002)
	// Registered pane-less by the claim proof would hide the case; place the
	// legacy peer on %3 of an unknown server directly.
	legacy := registerPane(t, r, "/w/old", "", "%9", 1001)
	r.mu.Lock()
	r.peers[legacy].peer.PaneID = ptr("%3")
	r.mu.Unlock()
	for range 5 {
		if p, ok := r.GetPeerByPane(proto.Pane{Socket: "/srv/b", ID: "%3"}); !ok || p.PeerID != exact {
			t.Fatalf("lookup found %v, want the exact match %s", p, exact)
		}
	}
}

// A known socket is never downgraded (#1231): a hook rehooked from the
// daemon, which could not tell its server, re-registers the same pane with
// no socket, and the peer keeps the one it had. A move to another pane takes
// the update's (unknown), and a new socket for the same pane replaces it.
func TestAKnownSocketIsKeptWhenTheSamePaneComesBackWithoutOne(t *testing.T) {
	r, _ := newRegistryWith(t, noTransport(), fakeLive{alive: map[int]bool{1001: true}})
	socketOf := func(id proto.PeerID) string {
		t.Helper()
		p, ok := r.GetPeer(id)
		if !ok {
			t.Fatalf("peer %s gone", id)
		}
		if p.TmuxSocket == nil {
			return ""
		}
		return *p.TmuxSocket
	}
	a := registerPane(t, r, "/w/a", "/srv/a", "%3", 1001)
	if again := registerPane(t, r, "/w/a", "", "%3", 1001); again != a {
		t.Fatalf("re-registration made a new peer %s, want %s", again, a)
	}
	if got := socketOf(a); got != "/srv/a" {
		t.Fatalf("after the same pane came back without a socket: %q, want /srv/a", got)
	}
	registerPane(t, r, "/w/a", "/srv/b", "%3", 1001)
	if got := socketOf(a); got != "/srv/b" {
		t.Fatalf("a new socket for the same pane: %q, want /srv/b", got)
	}
	registerPane(t, r, "/w/a", "", "%4", 1001)
	if got := socketOf(a); got != "" || !holdsPane(t, r, a, "%4") {
		t.Fatalf("a move to another pane without a socket kept %q", got)
	}
}
