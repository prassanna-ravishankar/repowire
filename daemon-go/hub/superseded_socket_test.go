package hub

import (
	"context"
	"testing"

	"github.com/coder/websocket"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A socket a reconnect replaced can still be open while its close handshake
// runs, and its client can still send. A status report from it is stale: it
// must not overwrite what the replacement reports (#1364). Its delivery_ack
// still counts: an ack can beat the close.
func TestAStatusFromASupersededSocketIsIgnored(t *testing.T) {
	s := newMailStack(t)
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	settle(t, s, oc)           // busy, reported on the current socket
	stale := &websocket.Conn{} // any socket that is not oc's current one
	s.h.dispatchConnected(context.Background(), oc.id, stale, []byte(`{"type":"status","status":"online","turn_state":"idle"}`), nil)
	if p, _ := s.h.reg.GetPeer(oc.id); p.Status != proto.StatusBusy || p.TurnState != proto.TurnWorking {
		t.Fatalf("a superseded socket's report applied: %s %s", p.Status, p.TurnState)
	}
}
