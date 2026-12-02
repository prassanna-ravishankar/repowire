package hub

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

func (s *inboxStack) waitResolution(t *testing.T, cid string) *state.InboxItem {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		items, _ := s.store.ListInbox(context.Background(), state.InboxFilter{})
		for i := range items {
			if items[i].CorrelationID == cid && items[i].Direction == state.InboxIn && items[i].Resolution != "" {
				return &items[i]
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never got a resolution", cid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An ask the human held that closes without them says how (#733): expired
// by its lifetime, or closed some other way. The human's own answer is the
// reply, not a resolution.
func TestAnAskClosedWithoutTheHumanSaysHow(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ask := func() string {
		return decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))["correlation_id"].(string)
	}
	ctx := context.Background()

	expired := ask()
	s.asks.Close(ctx, expired, "evicted")
	if item := s.waitResolution(t, expired); item.Resolution != "expired" || item.ResolvedBy != "daemon" || item.ReadAt == "" {
		t.Fatalf("expired item = %+v", item)
	}

	failed := ask()
	s.asks.Close(ctx, failed, "send_failed")
	if item := s.waitResolution(t, failed); item.Resolution != "closed" || item.ResolutionReason != "could not be delivered" || item.ReadSurface != "daemon" {
		t.Fatalf("closed item = %+v", item)
	}

	answered := ask()
	item := s.itemFor(t, answered)
	if got := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+item.ID+"/reply", map[string]any{"surface": "telegram", "text": "yes"})); got["action"] != "acked" {
		t.Fatalf("answer = %+v", got)
	}
	// Settles drain in order, so once a later close has its resolution the
	// answer's own settle has run. (inbox_settled is no marker: it is traced
	// only for items still unreplied, and the reply may land first, #748.)
	sentinel := ask()
	s.asks.Close(ctx, sentinel, "evicted")
	s.waitResolution(t, sentinel)
	if item := s.itemFor(t, answered); item.Resolution != "" || item.ReplyText != "yes" {
		t.Fatalf("answered item = %+v", item)
	}
}

// The startup sweep marks lost an unanswered ask item whose ask the daemon no
// longer holds, leaves open asks alone, and tells no surface.
func TestStartupSweepMarksLostAsks(t *testing.T) {
	s := newInboxStack(t)
	var refs atomic.Int64
	refs.Store(900)
	surface := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			ref := strconv.FormatInt(refs.Add(1), 10)
			return map[string]any{"status": "pushed", "surface_ref": ref, "surface_refs": []string{ref}}
		})
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	open := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "still open"}))["correlation_id"].(string)
	ctx := context.Background()
	gone := &state.InboxItem{ID: "inb-gone0001", Direction: state.InboxIn, Kind: "ask", TraceID: "ask-gone0001", TraceKind: "ask",
		FromPeerID: string(alpha.id), FromName: "alpha", CorrelationID: "ask-gone0001", Text: "from before", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := s.store.InsertInboxItem(ctx, gone); err != nil {
		t.Fatal(err)
	}

	n, err := s.h.inbox.SweepLost(ctx)
	if err != nil || n != 1 {
		t.Fatalf("sweep = %d %v", n, err)
	}
	if item, _ := s.store.InboxItem(ctx, gone.ID); item.Resolution != "lost" || item.ReadAt == "" {
		t.Fatalf("lost item = %+v", item)
	}
	if item := s.itemFor(t, open); item.Resolution != "" {
		t.Fatalf("an open ask was swept: %+v", item)
	}
	time.Sleep(100 * time.Millisecond)
	surface.mu.Lock()
	defer surface.mu.Unlock()
	for _, f := range surface.frames {
		if f["type"] == "inbox_resolved" {
			t.Fatalf("the sweep told a surface: %+v", f)
		}
	}
}

// An ask the human handed on that its new holder settles leaves the human's
// item closed, not waiting.
func TestAHandedOnAskClosesTheHumansItem(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))["correlation_id"].(string)
	if resp := postJSON(t, s.srv.URL+"/asks/"+cid+"/delegate", map[string]any{"to_peer": string(beta.id), "from_peer": "prass"}); resp.StatusCode != 200 {
		t.Fatalf("delegate = %d", resp.StatusCode)
	}
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	if got := decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": cid, "from_peer": string(beta.id), "message": "done"})); got["ok"] != true {
		t.Fatalf("beta's ack = %+v", got)
	}
	if item := s.waitResolution(t, cid); item.Resolution != "closed" || item.ResolutionReason != "handed on, and settled by its new holder" {
		t.Fatalf("item = %+v", item)
	}
}
