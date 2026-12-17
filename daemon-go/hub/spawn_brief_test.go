package hub

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

func lastFrameOf(t *testing.T, f *fakeTransport) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	frame, ok := f.lastFrame.(map[string]any)
	if !ok {
		t.Fatalf("last frame = %#v", f.lastFrame)
	}
	return frame
}

// A spawn's opening message reaches its runtime marked as the brief, once;
// a restart's message is ordinary mail.
func TestASpawnSeedIsDeliveredAsTheBriefOnce(t *testing.T) {
	withSeedTiming(t, time.Hour, time.Hour)
	for _, tc := range []struct {
		name  string
		brief bool
	}{{"spawn", true}, {"restart", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeedRig(t)
			r.h.holdSpawnSeed(context.Background(), "%42", "beta", seedBackend, seedPath, "alpha", "create DONE.txt", tc.brief)
			newcomer := r.register("%42", "repow-default-bbbb", "beta", proto.StatusOnline)
			r.waitEvent(t, "spawn_seed_delivered")
			frame := lastFrameOf(t, r.f)
			if got, _ := frame[proto.BriefKey].(bool); got != tc.brief || frame["type"] != string(proto.FrameNotify) {
				t.Fatalf("frame = %v, want brief %v on a notify", frame, tc.brief)
			}
			r.h.seedConnected(context.Background(), newcomer.PeerID)
			time.Sleep(50 * time.Millisecond)
			if r.sentTo(newcomer.PeerID) != 1 {
				t.Fatal("the brief was delivered twice")
			}
		})
	}
}

// A peer's send cannot make a brief: POST /notify has no field for it, and
// whatever the body says, the frame is an ordinary notify.
func TestASendCannotMakeABrief(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := &fakeRegistry{peers: []*proto.Peer{peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline), target}}
	ft := &fakeTransport{connected: map[proto.PeerID]bool{target.PeerID: true}, ackFrame: map[string]any{"status": "injected"}}
	srv, _ := newMessagingTestRig(t, reg, ft)
	resp := postJSON(t, srv.URL+"/notify", map[string]any{
		"from_peer": "alpha", "to_peer": "beta", "text": "do it", "brief": true, "Brief": true, "type": "brief",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	frame := lastFrameOf(t, ft)
	if _, marked := frame[proto.BriefKey]; marked || frame["type"] != string(proto.FrameNotify) {
		t.Fatalf("a send made a brief: %v", frame)
	}
}

// The held spawn seed is the only code that sets NotifyParams.Brief (or a
// MessageRef's): send, reply, forward and every other route build their
// params without it.
func TestOnlyTheSpawnSeedSetsBrief(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	var setters []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && key.Name == "Brief" {
					if v, ok := n.Value.(*ast.Ident); !ok || v.Name != "false" {
						setters = append(setters, rel)
					}
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Brief" {
						setters = append(setters, rel)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The seed (and an ACP spawn's opening message) sets it; Notify carries it to its MessageRef; the Stop drain
	// copies it from the queued delivery the daemon wrote.
	want := []string{"hub/acp_spawn.go", "hub/routes_session.go", "hub/spawn_seed.go", "service/delivery.go"}
	if strings.Join(setters, ",") != strings.Join(want, ",") {
		t.Fatalf("Brief is set in %v, want only %v", setters, want)
	}
}

// A queued brief (its runtime was busy) replays as one, on the socket and
// through the Stop hook's drain.
func TestAQueuedBriefReplaysAsOne(t *testing.T) {
	h := &Hub{}
	d := state.QueuedDelivery{DeliveryID: "d-1", Kind: state.DeliveryNotify, FromPeerName: "alpha", Text: "the task", Metadata: map[string]any{"message_id": "msg-1", proto.BriefKey: true}}
	frame, ok := h.queuedFrame(context.Background(), "repow-default-bbbb", "beta", d)
	if !ok || frame[proto.BriefKey] != true || frame["message_id"] != "msg-1" {
		t.Fatalf("replayed frame = %v", frame)
	}
	if !h.pendingDelivery(d).Brief {
		t.Fatal("the Stop drain does not see the brief")
	}
	d.Metadata = map[string]any{"message_id": "msg-2"}
	if frame, _ := h.queuedFrame(context.Background(), "repow-default-bbbb", "beta", d); frame[proto.BriefKey] != nil || h.pendingDelivery(d).Brief {
		t.Fatalf("an ordinary queued notify replays as a brief: %v", frame)
	}
}
