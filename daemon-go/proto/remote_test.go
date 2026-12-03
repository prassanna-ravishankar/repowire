package proto

import (
	"encoding/json"
	"os"
	"testing"
)

// The vectors are shared with the Worker's port (hosted/src/circles.ts), so
// both sides classify a circle the same way.
func TestSharedCircle(t *testing.T) {
	raw, err := os.ReadFile("testdata/shared_circles.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Circle string `json:"circle"`
		Shared bool   `json:"shared"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors {
		if SharedCircle(v.Circle) != v.Shared {
			t.Errorf("SharedCircle(%q) = %v", v.Circle, !v.Shared)
		}
	}
}

func TestRemotePeerIDRoundTrip(t *testing.T) {
	id := RemotePeerID("laptop", "repow-1-abc")
	machine, peer, ok := ParseRemotePeerID(id)
	if !ok || machine != "laptop" || peer != "repow-1-abc" || !IsRemotePeerID(id) {
		t.Fatalf("%s -> %q %q %v", id, machine, peer, ok)
	}
	for _, bad := range []PeerID{"repow-1-abc", "remote:", "remote:laptop", "remote::x", "remote:laptop:"} {
		if _, _, ok := ParseRemotePeerID(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
}

func TestAddRemoteRefs(t *testing.T) {
	m := map[string]any{"peer": "remote:desk:p1", "from_peer_id": "repow-x", "to_peer_id": "remote:vm:p2", "peer_name": "remote:x:y"}
	AddRemoteRefs(m)
	if r, _ := m["remote"].(*RemoteRef); r == nil || *r != (RemoteRef{Machine: "desk", PeerID: "p1", Address: "p1@desk"}) {
		t.Fatalf("remote = %+v", m["remote"])
	}
	if r, _ := m["to_remote"].(*RemoteRef); r == nil || *r != (RemoteRef{Machine: "vm", PeerID: "p2", Address: "p2@vm"}) {
		t.Fatalf("to_remote = %+v", m["to_remote"])
	}
	if _, ok := m["from_remote"]; ok {
		t.Fatalf("a local id got from_remote: %+v", m)
	}
	for _, bad := range []string{"", "p1", "remote:desk", "remote::p"} {
		if Remote(bad) != nil {
			t.Fatalf("Remote(%q) is not nil", bad)
		}
	}
}
