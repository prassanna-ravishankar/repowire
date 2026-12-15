package hub

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// silentAgent connects as name and reads frames without acking them, as a
// hook whose ack was lost with its socket.
func (d *remoteDaemon) silentAgent(t *testing.T, name, circle string) (proto.PeerID, *websocket.Conn, chan map[string]any) {
	t.Helper()
	ctx := context.Background()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(d.srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if err := wsjson.Write(ctx, conn, proto.ConnectFrame{Type: proto.FrameConnect, DisplayName: proto.DisplayName(name), Circle: circle, Backend: proto.AgentClaudeCode, Role: proto.RoleAgent, Path: strp("/work/" + name)}); err != nil {
		t.Fatal(err)
	}
	var connected proto.ConnectedFrame
	if err := wsjson.Read(ctx, conn, &connected); err != nil || connected.Type != proto.FrameConnected {
		t.Fatalf("connect %s: %v %+v", name, err, connected)
	}
	frames := make(chan map[string]any, 4)
	go func() {
		for {
			var frame map[string]any
			if wsjson.Read(ctx, conn, &frame) != nil {
				return
			}
			if frame["type"] != "ping" {
				frames <- frame
			}
		}
	}()
	eventually(t, func() bool { return d.h.transport.IsConnected(connected.SessionID) })
	return connected.SessionID, conn, frames
}

// A cross-machine notify the recipient read, whose socket a reconnect then
// replaced before any receipt, is not sent again on the new socket: it
// settles uncertain (#1369). Before, the transport's re-send (#472) handed
// the replacement a second copy, breaking the at-most-once promise.
func TestACrossMachineNotifyThatMayHaveLandedIsNotSentAgain(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bobID, _, frames := beta.silentAgent(t, "bob", "proj")
	ctx := context.Background()
	target, _ := beta.h.reg.GetPeer(bobID)
	record, _, err := beta.store.CreateInbound(ctx, state.RemoteInbound{ID: newRemoteID("notif"), Kind: "notify", FromMachine: "alpha", From: state.RemotePrincipal{PeerID: string(asker.id), DisplayName: asker.name, Circle: "proj"}, ToPeerID: string(bobID), Text: "once only", CreatedAt: time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	type dispatched struct {
		got state.RemoteInbound
		err error
	}
	done := make(chan dispatched, 1)
	go func() {
		got, _, err := beta.h.dispatchRemote(ctx, record, target, "", "", nil)
		done <- dispatched{got, err}
	}()
	select {
	case f := <-frames:
		if text, _ := f["text"].(string); !strings.Contains(text, "once only") {
			t.Fatalf("first frame = %v", f)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the notify")
	}
	back := beta.agent(t, "bob", "proj", &bobID) // the replacement socket; it would ack
	select {
	case d := <-done:
		if d.err != nil || d.got.CloseReason != "uncertain" {
			t.Fatalf("dispatch = %+v %v, want uncertain", d.got, d.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dispatch never settled")
	}
	back.quiet(t, 300*time.Millisecond)
}
