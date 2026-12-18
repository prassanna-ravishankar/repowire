package peer

import (
	"context"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

func registerAt(t *testing.T, r *Registry, path string, backend proto.AgentType) proto.PeerID {
	t.Helper()
	id, _, err := r.AllocateAndRegister(context.Background(), AllocateParams{Circle: "one", Backend: backend, Path: &path, Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func nameOf(t *testing.T, r *Registry, id proto.PeerID) proto.DisplayName {
	t.Helper()
	p, ok := r.GetPeer(id)
	if !ok {
		t.Fatalf("peer %s gone", id)
	}
	return p.DisplayName
}

// The runtime's own session name becomes the address, renamed in place.
func TestApplyNativeNameRenamesInPlace(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	id := registerAt(t, r, "/work/a", proto.AgentClaudeCode)

	name, ok := r.ApplyNativeName(ctx, id, "  Fix Telegram access ")
	if !ok || name != "fix-telegram-access" || nameOf(t, r, id) != name {
		t.Fatalf("ApplyNativeName = %q, %v; peer named %q", name, ok, nameOf(t, r, id))
	}
	if name, _ := r.ApplyNativeName(ctx, id, ""); name != "fix-telegram-access" {
		t.Fatalf("an empty native name renamed the peer to %q", name)
	}
	if _, ok := r.ApplyNativeName(ctx, "repow-one-missing", "x"); ok {
		t.Fatal("an unknown peer reported ok")
	}
}

// A live holder pushes the name to -2; repeating the same native name keeps
// the suffixed address instead of re-deriving it on every report.
func TestApplyNativeNameSuffixesPastLiveHolderAndOnlyActsOnChange(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	a := registerAt(t, r, "/work/a", proto.AgentClaudeCode)
	b := registerAt(t, r, "/work/b", proto.AgentCodex)

	r.ApplyNativeName(ctx, a, "Shared")
	if name, _ := r.ApplyNativeName(ctx, b, "Shared"); name != "shared-2" {
		t.Fatalf("second holder = %q, want shared-2", name)
	}
	if _, err := r.MarkOffline(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	if name, _ := r.ApplyNativeName(ctx, b, "Shared"); name != "shared-2" {
		t.Fatalf("an unchanged native name was re-derived to %q", name)
	}
	if name, _ := r.ApplyNativeName(ctx, b, "Shared again"); name != "shared-again" {
		t.Fatalf("a changed native name = %q, want shared-again", name)
	}
}

// An offline ghost holding the name yields it.
func TestApplyNativeNameEvictsOfflineGhost(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	ghost := registerAt(t, r, "/work/a", proto.AgentClaudeCode)
	live := registerAt(t, r, "/work/b", proto.AgentCodex)
	r.ApplyNativeName(ctx, ghost, "Ghost")
	if _, err := r.MarkOffline(ctx, ghost, false); err != nil {
		t.Fatal(err)
	}
	if name, _ := r.ApplyNativeName(ctx, live, "Ghost"); name != "ghost" {
		t.Fatalf("live peer = %q, want ghost", name)
	}
	if _, ok := r.GetPeer(ghost); ok {
		t.Fatal("the offline ghost still holds a record")
	}
}

// A derived description (the spawn task, the runtime's title) fills an empty
// one and follows newer derived ones; one the agent or the human sets wins.
func TestSeedDescriptionFollowsUntilSet(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	id := registerAt(t, r, "/work/a", proto.AgentClaudeCode)

	if !r.SeedDescription(ctx, id, "Fix the Telegram login") {
		t.Fatal("an empty description was not seeded")
	}
	if !r.SeedDescription(ctx, id, "Telegram access fix") {
		t.Fatal("a newer derived description did not replace the derived one")
	}
	if p, _ := r.GetPeer(id); p.Description != "Telegram access fix" {
		t.Fatalf("description = %q", p.Description)
	}
	if _, err := r.UpdateDescription(ctx, string(id), "explicit", nil); err != nil {
		t.Fatal(err)
	}
	if r.SeedDescription(ctx, id, "Another title") {
		t.Fatal("a seed overwrote an explicit description")
	}
	if p, _ := r.GetPeer(id); p.Description != "explicit" {
		t.Fatalf("description = %q, want explicit", p.Description)
	}
}

// The human's surface names are never a runtime session's address.
func TestApplyNativeNameNeverTakesAHumanSurfaceName(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	id := registerAt(t, r, "/work/a", proto.AgentClaudeCode)
	for native, want := range map[string]proto.DisplayName{"Telegram": "telegram-2", "slack": "slack-2", " Dashboard ": "dashboard-2"} {
		if name, _ := r.ApplyNativeName(ctx, id, native); name != want {
			t.Errorf("%q renamed the peer to %q, want %q", native, name, want)
		}
	}
}

// "human" and the human peer's own name are reserved like the surfaces, for
// a runtime's session name and for an explicit rename (#743).
func TestNoRenameTakesTheHumansName(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	path := "/prass"
	human, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "default", Backend: proto.AgentHuman, Role: proto.RoleHuman, Path: &path, PreferredDisplayName: ptrName("prass")})
	if err != nil {
		t.Fatal(err)
	}
	r.SetHumanPeer(human)
	id := registerAt(t, r, "/work/a", proto.AgentClaudeCode)
	if name, _ := r.ApplyNativeName(ctx, id, "Human"); name != "human-2" {
		t.Errorf("native name Human renamed the peer to %q, want human-2", name)
	}
	for _, name := range []proto.DisplayName{"human", "prass", "dashboard", "telegram", "slack"} {
		if ok, _ := r.UpdateDisplayName(ctx, id, name); ok {
			t.Errorf("rename to %q was allowed", name)
		}
	}
	if ok, _ := r.UpdateDisplayName(ctx, id, "worker"); !ok || nameOf(t, r, id) != "worker" {
		t.Errorf("an ordinary rename failed: ok=%v name=%q", ok, nameOf(t, r, id))
	}
}

func ptrName(s string) *proto.DisplayName { n := proto.DisplayName(s); return &n }

// The name is kept as the runtime wrote it, next to the address derived from
// it: labels read it (hub.peerLabels).
func TestNativeNameIsTheNameAsReported(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	id := registerAt(t, r, "/work/a", proto.AgentClaudeCode)
	p, _ := r.GetPeer(id)
	if got := NativeName(p); got != "" {
		t.Fatalf("NativeName before any report = %q, want none", got)
	}
	if name, _ := r.ApplyNativeName(ctx, id, "Fix: the login flow"); name != "fix-the-login-flow" {
		t.Fatalf("address = %q, want fix-the-login-flow", name)
	}
	p, _ = r.GetPeer(id)
	if got := NativeName(p); got != "Fix: the login flow" {
		t.Fatalf("NativeName = %q, want the name as written", got)
	}
	if NativeName(nil) != "" || NativeName(&proto.Peer{}) != "" {
		t.Fatal("a peer without a reported name has one")
	}
}

// A title that changes while its address stays the same still changes the
// label a person reads, so open rosters are told: one peer_updated for the
// change, none for a repeat, and no second event when the address moved
// (peer_renamed already says that).
func TestATitleChangeThatKeepsTheAddressRefreshesRosters(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	id := registerAt(t, r, "/work/a", proto.AgentClaudeCode)
	count := func(typ string) int {
		n := 0
		for _, e := range r.GetEvents() {
			if e["type"] == typ && e["peer_id"] == string(id) {
				n++
			}
		}
		return n
	}

	r.ApplyNativeName(ctx, id, "Fix the login flow")
	if count("peer_renamed") != 1 || count("peer_updated") != 0 {
		t.Fatalf("a new address gave %d peer_renamed and %d peer_updated, want 1 and 0", count("peer_renamed"), count("peer_updated"))
	}
	if name, _ := r.ApplyNativeName(ctx, id, "Fix: the login flow"); name != "fix-the-login-flow" {
		t.Fatalf("the retitled session is addressed %q", name)
	}
	if count("peer_renamed") != 1 || count("peer_updated") != 1 {
		t.Fatalf("a new title on the same address gave %d peer_renamed and %d peer_updated, want 1 and 1", count("peer_renamed"), count("peer_updated"))
	}
	r.ApplyNativeName(ctx, id, "Fix: the login flow")
	if count("peer_updated") != 1 {
		t.Fatalf("repeating the title gave %d peer_updated, want 1", count("peer_updated"))
	}
}
