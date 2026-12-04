package hub

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

type replyContextRig struct {
	s       *inboxStack
	alpha   *wsClient
	cid, id string
	refs    atomic.Int64
}

func newReplyContextRig(t *testing.T, text string) *replyContextRig {
	t.Helper()
	r := &replyContextRig{s: newInboxStack(t)}
	r.refs.Store(700)
	r.s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code", "role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, func(map[string]any, int) map[string]any {
		ref := strconv.FormatInt(r.refs.Add(1), 10)
		return map[string]any{"status": "pushed", "surface_ref": ref, "surface_refs": []string{ref}}
	})
	r.alpha = r.s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	asked := decodeBody(t, postJSON(t, r.s.srv.URL+"/ask", map[string]any{"from_peer": string(r.alpha.id), "to_peer": "prass", "text": text}))
	r.cid = asked["correlation_id"].(string)
	r.s.waitStage(t, r.cid, "surface_pushed")
	original, err := r.s.store.InboxItemBySurfaceRef(context.Background(), "telegram", "701")
	if err != nil || original == nil || original.Kind != "ask" || original.CorrelationID != r.cid {
		t.Fatalf("original ask: %+v %v", original, err)
	}
	r.id = original.ID
	return r
}

func (r *replyContextRig) progress(t *testing.T) {
	t.Helper()
	_ = decodeBody(t, postJSON(t, r.s.srv.URL+"/notify", map[string]any{"from_peer": string(r.alpha.id), "to_peer": "prass", "text": "progress fixture-A", "correlation_id": r.cid}))
	deadline := time.Now().Add(3 * time.Second)
	for {
		it, _ := r.s.store.InboxItemBySurfaceRef(context.Background(), "telegram", "702")
		if it != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("progress not rendered")
		}
		time.Sleep(time.Millisecond)
	}
}
func (r *replyContextRig) reply(t *testing.T, ref, messageRef string) map[string]any {
	t.Helper()
	return decodeBody(t, postJSON(t, r.s.srv.URL+"/inbox/reply", map[string]any{"surface": "telegram", "surface_ref": ref, "ref": messageRef, "message_ref": messageRef, "text": "go", "answer_only": true}))
}

func TestReplyReceiptKeepsCanonicalAnsweredAskAcrossNewArrival(t *testing.T) {
	r := newReplyContextRig(t, "ship fixture-A?")
	r.progress(t)
	first := r.reply(t, "702", "703")
	t.Logf("first canonical receipt: %v", first)
	if first["action"] != "acked" || first["correlation_id"] != r.cid || first["item_id"] != r.id {
		t.Fatalf("receipt: %+v", first)
	}
	snapshot, ok := first["answered_earlier"].(map[string]any)
	if !ok || snapshot["item_id"] != r.id || snapshot["correlation_id"] != r.cid || snapshot["excerpt"] != "ship fixture-A?" || snapshot["surface_ref"] != "701" {
		t.Fatalf("wrong earlier ask: %+v", snapshot)
	}
	r.refs.Store(703) // the human reply consumed Telegram message703
	newer := decodeBody(t, postJSON(t, r.s.srv.URL+"/ask", map[string]any{"from_peer": string(r.alpha.id), "to_peer": "prass", "text": "never show fixture-B for reply-A"}))
	r.s.waitStage(t, fmt.Sprint(newer["correlation_id"]), "surface_pushed")
	duplicate := r.reply(t, "702", "703")
	t.Logf("duplicate after newer arrival: %v", duplicate)
	if duplicate["duplicate"] != true || duplicate["correlation_id"] != r.cid || duplicate["item_id"] != r.id || !reflect.DeepEqual(snapshot, duplicate["answered_earlier"]) {
		t.Fatalf("retargeted duplicate: %+v", duplicate)
	}
	if a, _ := r.s.asks.Get(fmt.Sprint(newer["correlation_id"])); a == nil || a.Closed {
		t.Fatal("newer ask was answered")
	}
}

func TestReplyReceiptDirectAnswerDoesNotAddContext(t *testing.T) {
	r := newReplyContextRig(t, "adjacent ask")
	got := r.reply(t, "701", "702")
	if got["action"] != "acked" || got["answered_earlier"] != nil {
		t.Fatalf("ordinary reply enriched: %+v", got)
	}
}

func TestReplyReceiptEarlierContextIsBoundedAndUsesOnlySuccessfulTargetPush(t *testing.T) {
	r := newReplyContextRig(t, "**question** "+strings.Repeat("é", 250))
	r.progress(t)
	// A failed target push and another surface must never supply the anchor.
	if err := r.s.store.RecordInboxPush(context.Background(), r.id, state.InboxPush{Surface: "telegram", Status: state.PushHeld, SurfaceRef: "999"}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.store.RecordInboxPush(context.Background(), r.id, state.InboxPush{Surface: "slack", Status: state.PushPushed, SurfaceRef: "123.456"}); err != nil {
		t.Fatal(err)
	}
	got := r.reply(t, "702", "703")
	snapshot, ok := got["answered_earlier"].(map[string]any)
	if !ok {
		t.Fatalf("missing context: %+v", got)
	}
	excerpt, _ := snapshot["excerpt"].(string)
	if snapshot["surface_ref"] != nil || !utf8.ValidString(excerpt) || utf8.RuneCountInString(excerpt) > 200 || strings.Contains(excerpt, "**") {
		t.Fatalf("unsafe context: %+v", snapshot)
	}
}

func TestReplyReceiptEarlierContextRequiresActualAnswer(t *testing.T) {
	r := newReplyContextRig(t, "do not claim an uncommitted answer")
	r.progress(t)
	r.s.asks.SetCloseGuard(func(*service.Ask, string) error { return errors.New("injected terminal rejection") })
	got := r.reply(t, "702", "703")
	if got["answered_earlier"] != nil {
		t.Fatalf("unaccepted terminal published context: %+v", got)
	}
	if ask, _ := r.s.asks.Get(r.cid); ask == nil || ask.Closed {
		t.Fatalf("guard did not keep ask open: %+v", ask)
	}
}
