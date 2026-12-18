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
	"github.com/repowire/repowire/daemon-go/service"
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
				if key, ok := n.Key.(*ast.Ident); ok && (key.Name == "Brief" || key.Name == "brief") {
					if v, ok := n.Value.(*ast.Ident); !ok || v.Name != "false" {
						setters = append(setters, rel)
					}
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					switch lhs := lhs.(type) {
					case *ast.SelectorExpr: // x.Brief = ...
						if lhs.Sel.Name == "Brief" || lhs.Sel.Name == "brief" {
							setters = append(setters, rel)
						}
					case *ast.IndexExpr: // frame[proto.BriefKey] = ..., frame["brief"] = ...
						if isBriefKey(lhs.Index) {
							setters = append(setters, rel)
						}
					}
				}
			case *ast.CallExpr: // holdSpawnSeed / holdOpeningMessage(..., true), messageMetadata(msg, pull, true)
				fn, method := n.Fun.(*ast.SelectorExpr)
				if (method && (fn.Sel.Name == "holdSpawnSeed" || fn.Sel.Name == "holdOpeningMessage")) || isIdent(n.Fun, "messageMetadata") {
					if last, ok := n.Args[len(n.Args)-1].(*ast.Ident); ok && last.Name == "true" {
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
	// Every setter, once per site: the spawn route holds its seed as a brief
	// and the seed carries it to NotifyParams (spawn_seed.go: the field and
	// its use); an ACP spawn's opening message; Notify's MessageRef and the
	// queued copy's metadata (delivery.go); the frame stamp (router.go); the
	// replayed frame (ws.go); the Stop drain's copy (routes_session.go).
	want := []string{"hub/acp_spawn.go", "hub/routes_session.go", "hub/routes_spawn.go", "hub/spawn_seed.go", "hub/spawn_seed.go", "hub/ws.go", "service/delivery.go", "service/delivery.go", "service/router.go"}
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

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// isBriefKey reports whether e names the brief frame field.
func isBriefKey(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.SelectorExpr:
		return e.Sel.Name == "BriefKey"
	case *ast.Ident:
		return e.Name == "BriefKey"
	case *ast.BasicLit:
		return e.Value == `"brief"`
	}
	return false
}

// A brief comes from a reserved name or one existing peer (as its peer_id),
// never free text that would read as another peer's name.
func TestABriefsSenderIsAPeerOrAReservedName(t *testing.T) {
	lead := peerWith("repow-dev-aaaa", "lead", "dev", proto.StatusOnline)
	squatter := peerWith("repow-dev-dddd", "system", "dev", proto.StatusOnline)
	human := peerWith("repow-human", "human", "dev", proto.StatusOnline) // the human peer, as its alias resolves
	twinA, twinB := peerWith("repow-dev-bbbb", "twin", "dev", proto.StatusOnline), peerWith("repow-ops-cccc", "twin", "ops", proto.StatusOnline)
	h := &Hub{}
	h.WithSpawn(nil, &fakeSpawnRegistry{peers: []*proto.Peer{lead, twinA, twinB, squatter, human}}, nil, "test-host", proto.CircleBoundarySession)
	for _, tc := range []struct{ from, want, refused string }{
		{"", mcpDefaultIdentity, ""},
		{"human", "human", ""},
		{"Human", "human", ""},
		{"@system", "", "ambiguous_sender"},  // a peer holds the name
		{"repowire-cli", "repowire-cli", ""}, // the CLI outside tmux or rex
		{"lead", "repow-dev-aaaa", ""},
		{"repow-dev-bbbb", "repow-dev-bbbb", ""},
		{"the-boss", "", "unknown_sender"},
		{"twin", "", "ambiguous_sender"},
	} {
		got, err := h.briefSender(tc.from)
		var refused string
		if spawnErr, ok := err.(*service.SpawnError); ok {
			detail, _ := spawnErr.Detail.(map[string]any)
			refused, _ = detail["error"].(string)
		}
		if got != tc.want || refused != tc.refused {
			t.Errorf("briefSender(%q) = %q, %v; want %q, refused %q", tc.from, got, err, tc.want, tc.refused)
		}
	}
}

// A spawn whose brief names an unknown sender is refused before any pane.
func TestASpawnWithAnUnknownBriefSenderLaunchesNothing(t *testing.T) {
	tmux := &fakeTmux{spawnResult: service.SpawnResult{DisplayName: "w", TmuxSession: "dev:w", PaneID: "%9"}}
	srv, _ := newSpawnTestHub(t, &fakeSpawnRegistry{}, tmux)
	resp := postSpawnJSON(t, srv, "/spawn", map[string]any{"path": t.TempDir(), "backend": "claude-code", "circle": "dev", "message": "do it", "from_peer": "the-boss"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || tmux.spawnConfig.Command != "" {
		t.Fatalf("status %d, launched %q: want 422 and no pane", resp.StatusCode, tmux.spawnConfig.Command)
	}
}
