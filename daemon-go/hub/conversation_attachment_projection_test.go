package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/state"
)

// Existing in-memory registry + owned TempDir SQLite fixture; no hook, upload,
// host HOME/cache, provider or real agent. Every connection owner is joined by
// newInboxStack cleanup before the store's owned directory is removed.
func TestAttachmentEvidenceDirectRoutePrivacyAndPaging(t *testing.T) {
	s := newInboxStack(t)
	agent := s.connect(t, map[string]any{"display_name": "files-fixture", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/fixture"}, nil)
	for _, id := range []string{"inb-files-a", "inb-files-b"} {
		row := state.InboxItem{ID: id, Direction: state.InboxIn, Kind: "notify", FromPeerID: string(agent.id), FromName: "files-fixture", Text: "body", Attachments: []map[string]any{{"id": "opaque", "filename": "fixture.txt", "path": "/not-exported"}}}
		if err := s.store.InsertInboxItem(context.Background(), &row); err != nil {
			t.Fatal(err)
		}
	}
	first := s.conversation(t, "peer="+string(agent.id)+"&limit=1")
	check := func(body map[string]any) {
		t.Helper()
		if body["attachment_projection"] == nil {
			t.Fatal("missing capability")
		}
		for _, raw := range anyList(body["items"]) {
			it := raw.(map[string]any)
			if it["attachment_evidence"] == nil {
				t.Fatal("missing evidence")
			}
			b, _ := json.Marshal(it)
			if strings.Contains(string(b), "/not-exported") {
				t.Fatal("path disclosed")
			}
		}
	}
	check(first)
	older := s.conversation(t, "peer="+string(agent.id)+"&limit=1&before="+url.QueryEscape(first["older"].(string)))
	check(older)
	check(s.conversation(t, "peer="+string(agent.id)+"&around=inb-files-a"))
	for _, zoom := range []string{"chatter", "all"} {
		b := s.conversation(t, "peer="+string(agent.id)+"&zoom="+zoom)
		encoded, _ := json.Marshal(b)
		if strings.Contains(string(encoded), "attachment_evidence") || b["attachment_projection"] != nil {
			t.Fatal("metadata escaped Direct")
		}
	}
	// The real route's existing auth boundary rejects an unauthenticated caller.
	s.h.authToken = "fixture-token"
	req := httptest.NewRequest(http.MethodGet, "http://unauthorized.test/conversation", nil)
	req.RemoteAddr = "203.0.113.1:4567"
	w := httptest.NewRecorder()
	s.h.requireAuth(s.h.handleConversation)(w, req)
	if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "fixture.txt") {
		t.Fatal("unauthenticated metadata")
	}
}
