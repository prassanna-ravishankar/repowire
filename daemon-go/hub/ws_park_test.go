package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// hugeText encodes to more than proto.FrameReadLimit: Go escapes '<' as
// <, six bytes each (rfcs/text-limits.md rule 3).
var hugeText = strings.Repeat("<", 3<<20)

// parkRig registers an addressable peer and queues three notifies for it:
// one before and one after a row no peer could read.
func parkRig(t *testing.T) (*Hub, *state.Store, proto.PeerID, *http.ServeMux) {
	t.Helper()
	h := newTestHub(t)
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	// Registered after the store's, so it runs first: a replay still writing
	// when the test returns finishes before the store closes (#825, as #839).
	t.Cleanup(h.wsHandlers.Wait)
	h.WithReadDeps(service.NewAskTracker(0), store)
	h.WithSessionRoutes(h.reg, store)
	path := "/work/app"
	accepting := proto.Provenance{Source: proto.SourceCodexAppServer, Addressable: true}
	mux := http.NewServeMux()
	h.Routes(mux)
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "app-codex", Path: &path, Backend: proto.AgentCodex, Circle: strptr("c"),
		Metadata: map[string]any{"runtime_session_id": "thread-park"}, Provenance: &accepting})
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	var registered RegisterResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &registered)
	id := proto.PeerID(registered.PeerID)
	base := time.Now().UTC().Add(-time.Minute)
	for i, row := range []struct{ id, text string }{{"d-1", "before"}, {"d-huge", hugeText}, {"d-3", "after"}} {
		if _, err := store.EnqueueDelivery(context.Background(), state.QueuedDelivery{
			DeliveryID: row.id, PeerID: string(id), Kind: state.DeliveryNotify, FromPeerName: "alpha", ToPeerName: "app-codex", Text: row.text,
		}, 3600, 10, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	return h, store, id, mux
}

func parkedEvents(h *Hub) int {
	n := 0
	for _, e := range h.reg.GetEvents() {
		if e["type"] == "delivery_parked" && e["delivery_id"] == "d-huge" {
			n++
		}
	}
	return n
}

// connectAndCollect connects as the peer and returns the delivery ids
// replayed to it: it reads until want notifies arrive (encoding an oversized
// row first can take a while under -race on a slow runner), or, when want is
// 0, until a quiet second passes.
func connectAndCollect(t *testing.T, h *Hub, id proto.PeerID, want int) []string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(h.HandleWS))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	path := "/work/app"
	accepting := proto.Provenance{Source: proto.SourceCodexAppServer, Addressable: true}
	if err := wsjson.Write(ctx, c, proto.ConnectFrame{Type: proto.FrameConnect, DisplayName: "app-codex", Circle: "c", Backend: proto.AgentCodex, Role: proto.RoleAgent, Path: &path, PeerID: &id, Provenance: &accepting}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for want == 0 || len(got) < want {
		readCtx := ctx
		if want == 0 {
			var cancelQuiet context.CancelFunc
			readCtx, cancelQuiet = context.WithTimeout(ctx, time.Second)
			defer cancelQuiet()
		}
		var frame map[string]any
		if err := wsjson.Read(readCtx, c, &frame); err != nil {
			if want > 0 {
				// Short of want: name why the read ended (#825).
				t.Logf("connectAndCollect: read ended after %v: %v", got, err)
			}
			return got
		}
		if frame["type"] == string(proto.FrameNotify) {
			got = append(got, frame["delivery_id"].(string))
		}
	}
	return got
}

// TestReplayParksAFrameNoPeerCouldRead: the rows before and after it are
// delivered on the same reconnect; it is kept, journaled once, and never
// tried again.
func TestReplayParksAFrameNoPeerCouldRead(t *testing.T) {
	h, store, id, _ := parkRig(t)
	ctx := context.Background()
	if got := connectAndCollect(t, h, id, 2); strings.Join(got, ",") != "d-1,d-3" {
		t.Fatalf("replayed %v, want d-1,d-3", got)
	}
	if kept, err := store.DeliveryQueued(ctx, "d-huge", time.Now()); err != nil || !kept {
		t.Fatalf("the parked row must be kept until its TTL: %v %v", kept, err)
	}
	if n := parkedEvents(h); n != 1 {
		t.Fatalf("delivery_parked events = %d, want 1", n)
	}
	if got := connectAndCollect(t, h, id, 0); len(got) != 0 {
		t.Fatalf("second reconnect replayed %v", got)
	}
	if n := parkedEvents(h); n != 1 {
		t.Fatalf("delivery_parked events after a second reconnect = %d, want 1", n)
	}
}

// TestDrainParksARowTheHookCouldNotRead: /deliveries/pending hands out the
// readable rows and parks the other, rather than one response no hook can
// decode losing them all.
func TestDrainParksARowTheHookCouldNotRead(t *testing.T) {
	h, store, id, mux := parkRig(t)
	req := httptest.NewRequest(http.MethodGet, "/deliveries/pending?peer_id="+string(id), nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("drain: %d %s", rec.Code, rec.Body.String())
	}
	var out PendingDeliveriesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range out.Deliveries {
		ids = append(ids, d.DeliveryID)
	}
	if strings.Join(ids, ",") != "d-1,d-3" || rec.Body.Len() > proto.FrameReadLimit {
		t.Fatalf("drained %v (%d bytes)", ids, rec.Body.Len())
	}
	if kept, _ := store.DeliveryQueued(context.Background(), "d-huge", time.Now()); !kept || parkedEvents(h) != 1 {
		t.Fatalf("kept %v, events %d", kept, parkedEvents(h))
	}
}

// TestDrainParksUnreadableRowsAcrossTheBatch: with max_results=1 and two
// unreadable rows ahead of a readable one, both are parked and the readable
// one is drained; neither unreadable row is handed out.
func TestDrainParksUnreadableRowsAcrossTheBatch(t *testing.T) {
	h, store, id, mux := parkRig(t)
	if _, err := store.EnqueueDelivery(context.Background(), state.QueuedDelivery{
		DeliveryID: "d-huge-2", PeerID: string(id), Kind: state.DeliveryNotify, FromPeerName: "alpha", ToPeerName: "app-codex", Text: hugeText,
	}, 3600, 10, time.Now().UTC().Add(-90*time.Second)); err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 3 {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/deliveries/pending?max_results=1&peer_id="+string(id), nil))
		var out PendingDeliveriesResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || rec.Body.Len() > proto.FrameReadLimit {
			t.Fatalf("drain: %d (%d bytes)", rec.Code, rec.Body.Len())
		}
		for _, d := range out.Deliveries {
			got = append(got, d.DeliveryID)
		}
	}
	events := 0
	for _, e := range h.reg.GetEvents() {
		if e["type"] == "delivery_parked" {
			events++
		}
	}
	if strings.Join(got, ",") != "d-1,d-3" || events != 2 {
		t.Fatalf("drained %v, parked events %d", got, events)
	}
}
