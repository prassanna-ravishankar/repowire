package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// Dedicated fake sockets, never a daemon/runtime/terminal connection.
func activitySocket(t *testing.T) *websocket.Conn {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		accepted <- c
	}))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	server := <-accepted
	readCtx, stopRead := context.WithCancel(context.Background())
	go func() {
		for {
			if _, _, err := client.Read(readCtx); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { stopRead(); client.CloseNow(); server.CloseNow(); srv.Close() })
	return server
}
func TestActivityAdmissionBindingAndPersistence(t *testing.T) {
	ctx := context.Background()
	h := newTestHub(t)
	dbPath := filepath.Join(t.TempDir(), "activity.db")
	s := statetest.NewStore(t, dbPath)
	h.store = s
	t.Cleanup(h.CloseBackground) // runs before the store's own cleanup (#1099)
	path := t.TempDir()
	id, _, err := h.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "test", Backend: proto.AgentCodex, Path: &path, Machine: "test-machine", Role: proto.RoleAgent, Provenance: &proto.Provenance{Source: proto.SourceCodexAppServer, Addressable: true}})
	if err != nil {
		t.Fatal(err)
	}
	who, session := string(id), "thread"
	_, err = s.UpsertObservation(ctx, state.Observation{PeerID: &who, Backend: "codex", ProjectPath: &path, RuntimeSessionID: &session})
	if err != nil {
		t.Fatal(err)
	}
	first := activitySocket(t)
	h.transport.Connect(ctx, &service.ConnectionInfo{SessionID: id, WS: first})
	var observed atomic.Int32
	h.reg.ObserveEvents(func(e peer.Event) {
		if e.Type == proto.ActivityEvent {
			observed.Add(1)
		}
	})
	a := h.commandAdmissionFor(ctx, id)
	o := proto.CommandObservation{Type: proto.FrameActivity, Profile: proto.CommandProfile, RuntimeSessionID: session, TurnID: "turn", ItemID: "item", Phase: "started", Status: "inProgress", Command: "test"}
	emit := func(conn *websocket.Conn, value proto.CommandObservation) {
		raw, _ := json.Marshal(value)
		h.ingestCommand(ctx, id, conn, raw, a)
	}
	otherPeer, otherRuntime := "other-peer", "someone-else"
	if _, err = s.UpsertObservation(ctx, state.Observation{PeerID: &otherPeer, Backend: "codex", ProjectPath: &path, RuntimeSessionID: &otherRuntime}); err != nil {
		t.Fatal(err)
	}
	wrong := o
	wrong.RuntimeSessionID = otherRuntime
	emit(first, wrong)
	if observed.Load() != 0 {
		t.Fatal("wrong binding published")
	}
	emit(first, o)
	emit(first, o)
	if observed.Load() != 1 {
		t.Fatal("duplicate fanout", observed.Load())
	}
	second := activitySocket(t)
	h.transport.Connect(ctx, &service.ConnectionInfo{SessionID: id, WS: second})
	a = h.commandAdmissionFor(ctx, id)
	end := o
	end.Phase = "completed"
	end.Status = "completed"
	exit := 0
	end.ExitCode = &exit
	emit(first, end)
	if observed.Load() != 1 {
		t.Fatal("stale socket accepted")
	}
	emit(second, end)
	if observed.Load() != 2 {
		t.Fatal("current completion rejected", observed.Load())
	}
	// Terminal drift is one durable references-only marker, never raw output.
	drift := end
	secret := "CONFLICTING-SECRET"
	drift.Output = &secret
	emit(second, drift)
	emit(second, drift)
	if observed.Load() != 3 {
		t.Fatal("conflict not durably deduplicated", observed.Load())
	}
	events, readErr := s.LoadRecentEvents(ctx, 20)
	if readErr != nil {
		t.Fatal(readErr)
	}
	encoded, _ := json.Marshal(events)
	if strings.Contains(string(encoded), secret) {
		t.Fatal("conflicting output leaked")
	}
	var conflict bool
	for _, event := range events {
		if body, ok := event["state"].(map[string]any); ok && body["conflict"] == true {
			conflict = true
		}
	}
	if !conflict {
		t.Fatal("conflict missing from restart projection")
	}
	// A DB write failure AFTER successful binding lookup must fan out nothing.
	external, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer external.Close()
	_, err = external.Exec(`CREATE TRIGGER reject_activity BEFORE INSERT ON events WHEN NEW.type='runtime_activity' BEGIN SELECT RAISE(FAIL,'test failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	next := o
	next.ItemID = "new-item"
	emit(second, next)
	if observed.Load() != 3 {
		t.Fatal("failed DB write was published")
	}
	// A new binding of this SAME peer must not authorize the old socket's
	// session just because the historical binding still has an active flag.
	if _, err = external.Exec(`DROP TRIGGER reject_activity`); err != nil {
		t.Fatal(err)
	}
	newerRuntime := "newer-thread"
	if _, err = s.UpsertObservation(ctx, state.Observation{PeerID: &who, Backend: "codex", ProjectPath: &path, RuntimeSessionID: &newerRuntime, ObservedAt: time.Now().Add(time.Second).Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	emit(second, next)
	if observed.Load() != 3 {
		t.Fatal("old pinned binding survived session change")
	}
	a = h.commandAdmissionFor(ctx, id)
	emit(second, next) // caller still cannot select the old own-session binding
	if observed.Load() != 3 {
		t.Fatal("body selected historical own binding")
	}
	next.RuntimeSessionID = newerRuntime
	emit(second, next)
	if observed.Load() != 4 {
		t.Fatal("new server-selected binding unavailable")
	}
}
func TestActivityReadCutoff(t *testing.T) {
	now := time.Now().UTC()
	h := (&Hub{}).WithRetention(state.RetentionPolicy{Content: time.Hour, Records: 24 * time.Hour}, nil)
	events := []map[string]any{{"type": proto.ActivityEvent, "timestamp": now.Add(-2 * time.Hour).Format(time.RFC3339Nano)}, {"type": proto.ActivityEvent, "timestamp": now.Format(time.RFC3339Nano)}, {"type": proto.ActivityEvent, "timestamp": "bad"}, {"type": "chat_turn", "timestamp": "bad"}}
	kept := h.filterActivity(events, now)
	if len(kept) != 2 || kept[0]["type"] != proto.ActivityEvent || kept[1]["type"] != "chat_turn" {
		t.Fatal(kept)
	}
}
