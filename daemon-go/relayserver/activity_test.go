package relayserver

import "testing"

func TestActivityExcludedFromShares(t *testing.T) {
	for _, share := range []ShareToken{{PeerID: "peer", PeerName: "name"}, {PeerName: "name"}} {
		if share.shows(map[string]any{"type": "runtime_activity", "peer_id": "peer", "peer": "name"}) {
			t.Fatal("activity leaked through share")
		}
		if !share.shows(map[string]any{"type": "chat_turn", "peer_id": "peer", "peer": "name"}) {
			t.Fatal("ordinary share changed")
		}
	}
}
