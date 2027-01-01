package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// The daemon's own ask, delegate and reassign paths record each party on the
// stage that names it, so a thread they create is not protected for missing
// provenance, and a peer that chooses private protects its threads.
func TestAskPathsRecordProvenance(t *testing.T) {
	ctx := context.Background()
	alpha, beta, gamma, delta := alphaPeer(), betaPeer(), gammaPeer(), deltaPeer()
	r := newDelegateRig(t, alpha, beta, gamma, delta)
	r.h.deliveryTraces = r.store
	w := service.NewWire(r.asks, r.store, r.reg, r.store, config.Defaults().Wire.Stuck)
	r.h.WithWire(w)
	thread := func(cid string) service.WireThread {
		t.Helper()
		got, ok, err := w.Thread(ctx, cid)
		if err != nil || !ok {
			t.Fatalf("thread %s: %v %v", cid, ok, err)
		}
		return got
	}
	parties := func(th service.WireThread) []proto.PeerID {
		var out []proto.PeerID
		for _, p := range th.Provenance {
			if p.Circle != "default" || p.Role != proto.RoleAgent || p.Private || p.Unknown {
				t.Fatalf("recorded %+v", p)
			}
			out = append(out, p.PeerID)
		}
		return out
	}
	same := func(got []proto.PeerID, want ...*proto.Peer) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range want {
			if got[i] != want[i].PeerID {
				return false
			}
		}
		return true
	}

	cid := r.ask(t, alpha, beta, "who owns the release?")
	if th := thread(cid); th.Protected || !same(parties(th), alpha, beta) {
		t.Fatalf("created: protected %q, provenance %+v", th.ProtectedBy, th.Provenance)
	}
	if status, out := r.delegate(t, cid, beta, gamma, "yours"); status != http.StatusOK {
		t.Fatalf("delegate: %d %v", status, out)
	}
	if th := thread(cid); th.Protected || !same(parties(th), alpha, beta, beta, gamma) {
		t.Fatalf("delegated: protected %q, provenance %+v", th.ProtectedBy, th.Provenance)
	}
	if _, err := r.h.reassignAsk(ctx, cid, "delta", "release owner"); err != nil {
		t.Fatal(err)
	}
	if th := thread(cid); th.Protected || !same(parties(th), alpha, beta, beta, gamma, delta) {
		t.Fatalf("reassigned: protected %q, provenance %+v", th.ProtectedBy, th.Provenance)
	}

	if _, err := r.h.setWireVisibility(ctx, "gamma", "hidden"); err == nil {
		t.Fatal("an unknown visibility was accepted")
	}
	if _, err := r.h.setWireVisibility(ctx, "gamma", service.WirePrivate); err != nil {
		t.Fatal(err)
	}
	if th := thread(cid); th.ProtectedBy != service.WirePrivate {
		t.Fatalf("a private former holder: protected_by %q", th.ProtectedBy)
	}
	// The choice is durable: a fresh view over the same store reads it.
	fresh := service.NewWire(r.asks, r.store, r.reg, r.store, config.Defaults().Wire.Stuck)
	if !fresh.Private(ctx, gamma.PeerID) {
		t.Fatal("visibility did not persist")
	}
}

// A notify records its parties on resolved_peer, where they are first known.
func TestNotifyRecordsProvenance(t *testing.T) {
	ctx := context.Background()
	alpha, beta := alphaPeer(), betaPeer()
	reg := &fakeRegistry{peers: []*proto.Peer{alpha, beta}}
	ft := &fakeTransport{connected: map[proto.PeerID]bool{beta.PeerID: true}, ackFrame: map[string]any{"status": "injected"}}
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	mr := NewMessagingRoutes(service.NewPeerDelivery(reg, newRouterWithFake(ft), ft, nil, &fakeQueue{}), noopRepairer{}, store)
	mr.wire = service.NewWire(service.NewAskTracker(0), store, reg, store, config.Defaults().Wire.Stuck)
	_, id, err := mr.notifyTraced(ctx, service.NotifyParams{FromPeer: "alpha", ToPeer: "beta", Text: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	th, ok, err := mr.wire.Thread(ctx, id)
	if err != nil || !ok || th.Protected || len(th.Provenance) != 2 || th.Provenance[0].PeerID != alpha.PeerID || th.Provenance[1].PeerID != beta.PeerID {
		t.Fatalf("notify thread: %v %v %+v", ok, err, th)
	}
}

// A notify that fails ends its thread, whatever the error: left at created, Wire
// shows it as sent and open (#1622).
func TestFailedNotifyEndsItsThread(t *testing.T) {
	ctx := context.Background()
	alpha, beta := alphaPeer(), betaPeer()
	for _, tc := range []struct {
		name, stage string
		reg         *fakeRegistry
		ackErr      error
	}{
		{"full inbox", "send_failed", &fakeRegistry{peers: []*proto.Peer{alpha, beta}}, state.ErrInboxFull},
		{"store failure", "send_failed", &fakeRegistry{peers: []*proto.Peer{alpha, beta}}, fmt.Errorf("%w: disk I/O error", service.ErrQueueUnavailable)},
		{"refused sender", "send_failed", &fakeRegistry{checkErr: errors.New("Unknown peer: ghost")}, nil},
		{"no connection", "no_connection", &fakeRegistry{peers: []*proto.Peer{alpha, beta}}, service.ErrNotConnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := &fakeTransport{connected: map[proto.PeerID]bool{beta.PeerID: true}, ackErr: tc.ackErr}
			store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
			mr := NewMessagingRoutes(service.NewPeerDelivery(tc.reg, newRouterWithFake(ft), ft, nil, nil), noopRepairer{}, store)
			wire := service.NewWire(service.NewAskTracker(0), store, tc.reg, store, config.Defaults().Wire.Stuck)
			_, id, err := mr.notifyTraced(ctx, service.NotifyParams{FromPeer: "alpha", ToPeer: "beta", Text: "ping"})
			if err == nil {
				t.Fatal("the notify did not fail")
			}
			th, ok, err := wire.Thread(ctx, id)
			if err != nil || !ok || th.State != "failed" {
				t.Fatalf("thread: %v %v state %q, want failed", ok, err, th.State)
			}
			rows, err := store.StagesFor(ctx, id)
			if err != nil || len(rows) != 2 || rows[1].Stage != tc.stage {
				t.Fatalf("stages: %v %+v, want created then %s", err, rows, tc.stage)
			}
		})
	}
}

// hangUpTransport is a send whose caller hangs up while it is under way.
type hangUpTransport struct {
	*fakeTransport
	hangUp context.CancelFunc
}

func (t *hangUpTransport) SendAndWaitDeliveryAck(ctx context.Context, id proto.PeerID, v any, timeout time.Duration) (map[string]any, error) {
	t.hangUp()
	return t.fakeTransport.SendAndWaitDeliveryAck(ctx, id, v, timeout)
}

// A notify's thread ends though its caller has hung up. One that may have
// landed reads unverified, never as failed; the trace says why in a fixed
// word, not in the error's text, which can name peers and circles.
func TestANotifyEndsItsThreadAsFarAsIsKnown(t *testing.T) {
	alpha, beta := alphaPeer(), betaPeer()
	lost := fmt.Errorf("%w: %w: %s", service.ErrNotConnected, service.ErrReceiptLost, beta.PeerID)
	lostToCaller := fmt.Errorf("%w: %w", service.ErrReceiptLost, context.Canceled)
	for _, tc := range []struct {
		name                 string
		access, ack, queue   error
		hangUp               bool
		stage, reason, state string
	}{
		{name: "hung up before the write", hangUp: true, ack: context.Canceled, stage: "send_failed", reason: "cancelled", state: "failed"},
		{name: "hung up after the write", hangUp: true, ack: lostToCaller, stage: "websocket_sent", reason: "receipt_lost", state: "unverified"},
		{name: "hung up as it was delivered", hangUp: true, stage: "thread_input_accepted", state: "delivered"},
		{name: "receipt lost, queue failed", ack: lost, queue: errors.New("disk I/O error"), stage: "websocket_sent", reason: "receipt_lost", state: "unverified"},
		{name: "receipt lost, queue off", ack: lost, stage: "websocket_sent", reason: "receipt_lost", state: "unverified"},
		{name: "circle refused", access: errors.New("Circle boundary: alpha (red) cannot access beta (blue)"), stage: "send_failed", reason: "circle_boundary", state: "failed"},
		{name: "unknown peer", access: errors.New("Unknown peer: ghost"), stage: "send_failed", reason: "unknown_peer", state: "failed"},
		{name: "no connection", ack: service.ErrNotConnected, stage: "no_connection", reason: "no_live_transport", state: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ft := &fakeTransport{connected: map[proto.PeerID]bool{beta.PeerID: true}, ackErr: tc.ack, ackFrame: map[string]any{"status": "accepted"}}
			var transport service.Transport = ft
			if tc.hangUp {
				transport = &hangUpTransport{ft, cancel}
			}
			reg := &fakeRegistry{peers: []*proto.Peer{alpha, beta}, checkErr: tc.access}
			store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
			queue := &fakeQueue{enqueueErr: tc.queue, enqueueNil: true}
			mr := NewMessagingRoutes(service.NewPeerDelivery(reg, service.NewMessageRouter(transport, nil), transport, nil, queue), noopRepairer{}, store)
			_, id, err := mr.notifyTraced(ctx, service.NotifyParams{FromPeer: "alpha", ToPeer: "beta", Text: "ping"})
			if (err == nil) != (tc.reason == "") {
				t.Fatalf("err = %v", err)
			}

			ctx = context.Background()
			rows, err := store.StagesFor(ctx, id)
			if err != nil || len(rows) < 2 {
				t.Fatalf("stages: %v %+v, want created and an outcome", err, rows)
			}
			last := rows[len(rows)-1]
			if reason, _ := last.Detail["error"].(string); last.Stage != tc.stage || reason != tc.reason {
				t.Fatalf("last stage %s %+v, want %s %q", last.Stage, last.Detail, tc.stage, tc.reason)
			}
			wire := service.NewWire(service.NewAskTracker(0), store, reg, store, config.Defaults().Wire.Stuck)
			if th, ok, err := wire.Thread(ctx, id); err != nil || !ok || th.Open || th.State != tc.state {
				t.Fatalf("thread: %v %v open %v state %q, want closed as %s", ok, err, th.Open, th.State, tc.state)
			}
		})
	}
}

// inboxRegistry is a fakeRegistry an inbox can use.
type inboxRegistry struct{ *fakeRegistry }

func (inboxRegistry) UpdateMetadataByName(context.Context, string, map[string]any) (bool, error) {
	return true, nil
}

// hangUpInboxStore is an inbox whose caller hangs up as its item is stored.
type hangUpInboxStore struct {
	*state.Store
	hangUp context.CancelFunc
}

func (s *hangUpInboxStore) InsertInboxItem(ctx context.Context, item *state.InboxItem) error {
	defer s.hangUp()
	return s.Store.InsertInboxItem(ctx, item)
}

// The human's inbox records its own outcome. Once the item is stored it was
// delivered, whether or not the caller is still there.
func TestANotifyStoredForTheHumanEndsItsThreadThoughTheCallerHungUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	human := &proto.Peer{PeerID: "repow-h", DisplayName: "prass", Role: proto.RoleHuman, Status: proto.StatusOnline}
	reg := &fakeRegistry{peers: []*proto.Peer{alphaPeer(), human}}
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	ft, asks := &fakeTransport{}, service.NewAskTracker(0)
	inbox := service.NewInbox(&hangUpInboxStore{store, cancel}, inboxRegistry{reg}, ft, asks, config.HumanConfig{})
	t.Cleanup(inbox.Close)
	inbox.SetHuman(human.PeerID, human.DisplayName)
	mr := NewMessagingRoutes(service.NewPeerDelivery(reg, newRouterWithFake(ft), ft, asks, nil).WithInbox(inbox), noopRepairer{}, store)
	_, id, err := mr.notifyTraced(ctx, service.NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "done"})
	if err != nil || ctx.Err() == nil {
		t.Fatalf("notify err %v, caller %v; want it stored and the caller gone", err, ctx.Err())
	}
	wire := service.NewWire(asks, store, reg, store, config.Defaults().Wire.Stuck)
	if th, ok, err := wire.Thread(context.Background(), id); err != nil || !ok || th.Open || th.State != "delivered" {
		t.Fatalf("thread: %v %v open %v state %q, want closed as delivered", ok, err, th.Open, th.State)
	}
}

// A peer sets its own visibility over MCP. The operator route takes only the
// daemon token.
func TestWireVisibilitySurfaces(t *testing.T) {
	alpha, beta := alphaPeer(), betaPeer()
	r := newDelegateRig(t, alpha, beta)
	r.h.WithWire(service.NewWire(r.asks, r.store, r.reg, r.store, config.Defaults().Wire.Stuck))
	r.h.authToken = "tok"
	mux := http.NewServeMux()
	r.h.registerWireRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	post := func(token, body string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/peers/beta/wire-visibility", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := post("", `{"mode":"private"}`); status != http.StatusUnauthorized {
		t.Fatalf("no token: %d", status)
	}
	if status := post("tok", `{"mode":"hidden"}`); status != http.StatusUnprocessableEntity {
		t.Fatalf("bad mode: %d", status)
	}
	if status := post("tok", `{"mode":"private"}`); status != http.StatusOK || !r.h.wire.Private(context.Background(), beta.PeerID) {
		t.Fatalf("operator set: %d", status)
	}
}
