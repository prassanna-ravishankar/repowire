package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

// newEventsRig builds a hub with a real registry and an httptest server serving
// ONLY the events route group, so the test is independent of the other HTTP
// groups' wiring state. Auth is disabled (empty token via newTestHub).
func newEventsRig(t *testing.T) (*Hub, *httptest.Server) {
	t.Helper()
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.EventRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return h, srv
}

// postJSON is the package-shared test helper (routes_messaging_test.go /
// routes_ask_lifecycle_test.go); reused here, not redeclared.

// TestIngestChatTurnCanonicalizesAndAppears posts a chat turn resolved by
// pane_id, asserts the daemon canonicalises "peer" to the registered display
// name and stamps the canonical peer_id, then asserts GET /events surfaces the
// recorded chat_turn event with that canonical shape. This is the primary
// endpoint round-trip for the route group.
func TestIngestChatTurnCanonicalizesAndAppears(t *testing.T) {
	h, srv := newEventsRig(t)

	pane := "%7"
	path := "/work/repowire"
	id, name, err := h.reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
		Circle:  "default",
		Backend: proto.AgentClaudeCode,
		Path:    &path,
		PaneID:  &pane,
		Role:    proto.RoleAgent,
		Machine: "test-machine",
	})
	if err != nil {
		t.Fatalf("AllocateAndRegister: %v", err)
	}

	// Post a chat turn addressed only by pane_id, with a deliberately wrong
	// "peer" name the daemon must overwrite with the canonical display_name.
	resp := postJSON(t, srv.URL+"/events/chat", map[string]any{
		"peer":    "stale-name",
		"role":    "assistant",
		"text":    "hello mesh",
		"turn_id": "turn-abc",
		"pane_id": pane,
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /events/chat status = %d, want 200", resp.StatusCode)
	}
	var ok okResponse
	if err := json.NewDecoder(resp.Body).Decode(&ok); err != nil || !ok.OK {
		t.Fatalf("expected {ok:true}, got ok=%v err=%v", ok.OK, err)
	}

	// GET /events must surface the chat_turn with canonical peer_id + name.
	events := getEventsT(t, srv.URL+"/events")
	var found map[string]any
	for _, ev := range events {
		if ev["type"] == "chat_turn" {
			found = ev
			break
		}
	}
	if found == nil {
		t.Fatalf("chat_turn event not found in %d events", len(events))
	}
	if got := found["peer_id"]; got != string(id) {
		t.Errorf("peer_id = %v, want canonical %q", got, id)
	}
	if got := found["peer"]; got != string(name) {
		t.Errorf("peer = %v, want canonical display_name %q", got, name)
	}
	if got := found["text"]; got != "hello mesh" {
		t.Errorf("text = %v, want %q", got, "hello mesh")
	}
}

// TestChatDeltaDroppedAfterFinal verifies a chat_turn finalises its turn_id so a
// later chat_delta for the same (session,turn) is dropped with 200 (no retry
// loop) and never lands as an event.
func TestChatDeltaDroppedAfterFinal(t *testing.T) {
	_, srv := newEventsRig(t)

	sess := "sess-1"
	// Finalise the turn via a chat_turn.
	r1 := postJSON(t, srv.URL+"/events/chat", map[string]any{
		"peer":       "p",
		"role":       "assistant",
		"text":       "done",
		"turn_id":    "t-1",
		"session_id": sess,
	})
	r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d", r1.StatusCode)
	}

	// A late delta for the same turn must be dropped with 200.
	r2 := postJSON(t, srv.URL+"/events/chat_delta", map[string]any{
		"peer":        "p",
		"role":        "assistant",
		"turn_id":     "t-1",
		"session_id":  sess,
		"chunk_index": 0,
		"kind":        "text",
		"text":        "late chunk",
	})
	r2.Body.Close()
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("dropped delta status = %d, want 200", r2.StatusCode)
	}

	// No chat_turn_delta should have been recorded for the finalised turn.
	for _, ev := range getEventsT(t, srv.URL+"/events") {
		if ev["type"] == "chat_turn_delta" {
			t.Fatalf("late delta should not be recorded: %+v", ev)
		}
	}
}

// TestEventsSinceFiltersByID confirms the gap-recoverable since= cursor returns
// only events after the supplied id.
func TestEventsSinceFiltersByID(t *testing.T) {
	_, srv := newEventsRig(t)

	for _, txt := range []string{"one", "two", "three"} {
		r := postJSON(t, srv.URL+"/events/chat", map[string]any{
			"peer": "p", "role": "user", "text": txt,
		})
		r.Body.Close()
	}

	all := getEventsT(t, srv.URL+"/events")
	if len(all) < 3 {
		t.Fatalf("want >=3 events, got %d", len(all))
	}
	firstID, _ := all[0]["id"].(string)
	if firstID == "" {
		t.Fatalf("event missing id: %+v", all[0])
	}

	after := getEventsT(t, srv.URL+"/events?since="+firstID)
	if len(after) != len(all)-1 {
		t.Fatalf("since=first returned %d events, want %d", len(after), len(all)-1)
	}
	for _, ev := range after {
		if ev["id"] == firstID {
			t.Fatalf("since cursor must exclude the named id")
		}
	}
}

func getEventsT(t *testing.T, url string) []map[string]any {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d", url, resp.StatusCode)
	}
	var events []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&events); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	return events
}

// A chat turn or delta posted by name alone carries its peer's id, so an
// id-bound reader such as a share link still sees it after a rename. A name
// that resolves to no peer is not stamped.
func TestNameOnlyChatEventsCarryThePeerID(t *testing.T) {
	h, srv := newEventsRig(t)
	path := "/work/repowire"
	id, name, err := h.reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
		Circle: "default", Backend: proto.AgentClaudeCode, Path: &path, Role: proto.RoleAgent, Machine: "test-machine",
	})
	if err != nil {
		t.Fatalf("AllocateAndRegister: %v", err)
	}
	for _, post := range []struct{ route, peer, turn string }{
		{"/events/chat", string(name), "turn-named"},
		{"/events/chat_delta", string(name), "turn-delta"},
		{"/events/chat", "nobody", "turn-unknown"},
	} {
		resp := postJSON(t, srv.URL+post.route, map[string]any{"peer": post.peer, "role": "assistant", "text": "hi", "turn_id": post.turn})
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s = %d", post.route, resp.StatusCode)
		}
	}
	stamped := map[string]any{}
	for _, ev := range getEventsT(t, srv.URL+"/events") {
		if turn, _ := ev["turn_id"].(string); turn != "" {
			stamped[turn] = ev["peer_id"]
		}
	}
	if stamped["turn-named"] != string(id) || stamped["turn-delta"] != string(id) {
		t.Fatalf("name-only events not stamped with %s: %v", id, stamped)
	}
	if got, ok := stamped["turn-unknown"]; !ok || got != nil {
		t.Fatalf("an unknown name was stamped or lost: %v", stamped)
	}
}

// TestChatBodiesUpTo16MiBAreRead: the daemon never refuses an ordinary turn
// for its length (an old sender can post 2 MiB), and bounds memory at 16 MiB.
func TestChatBodiesUpTo16MiBAreRead(t *testing.T) {
	_, srv := newEventsRig(t)
	for _, path := range []string{"/events/chat", "/events/chat_delta"} {
		resp := postJSON(t, srv.URL+path, map[string]any{"peer": "nobody", "role": "assistant", "text": strings.Repeat("a", 2<<20), "turn_id": "turn-big"})
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s with 2 MiB: status %d", path, resp.StatusCode)
		}
		resp = postJSON(t, srv.URL+path, map[string]any{"peer": "nobody", "role": "assistant", "text": strings.Repeat("a", 17<<20), "turn_id": "turn-huge"})
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s with 17 MiB: status %d, want 413", path, resp.StatusCode)
		}
	}
}

// TestChatPostMarksReachTheEvent: a turn its sender cut says so in the event.
func TestChatPostMarksReachTheEvent(t *testing.T) {
	_, srv := newEventsRig(t)
	for _, post := range []struct {
		path string
		body map[string]any
	}{
		{"/events/chat", map[string]any{"peer": "nobody", "role": "assistant", "text": "head", "turn_id": "turn-cut", "text_truncated": true, "text_bytes": 2097152, "tool_calls_omitted": 7}},
		{"/events/chat_delta", map[string]any{"peer": "nobody", "role": "assistant", "text": "head", "turn_id": "turn-cut-delta", "text_truncated": true, "text_bytes": 2097152, "tool_calls_omitted": 1}},
	} {
		resp := postJSON(t, srv.URL+post.path, post.body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", post.path, resp.StatusCode)
		}
	}
	found := 0
	for _, ev := range getEventsT(t, srv.URL+"/events") {
		data, _ := ev["data"].(map[string]any)
		if data == nil {
			data = ev
		}
		switch data["turn_id"] {
		case "turn-cut", "turn-cut-delta":
			if data["text_truncated"] != true || data["text_bytes"] != float64(2097152) || data["tool_calls_omitted"] == nil {
				t.Fatalf("event %v lost the marks", data)
			}
			found++
		}
	}
	if found != 2 {
		t.Fatalf("found %d marked events, want 2", found)
	}
}

// TestChatBodyIsOneJSONValue: trailing content is refused, and the size limit
// covers the whole body, not just the first value.
func TestChatBodyIsOneJSONValue(t *testing.T) {
	_, srv := newEventsRig(t)
	post := func(body string) int {
		resp, err := http.Post(srv.URL+"/events/chat", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	turn := `{"peer":"nobody","role":"assistant","text":"hi","turn_id":"turn-one"}`
	if got := post(turn + ` {"more":1}`); got != http.StatusUnprocessableEntity {
		t.Fatalf("trailing value: %d, want 422", got)
	}
	if got := post(turn + strings.Repeat(" ", 17<<20)); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("trailing 17 MiB of whitespace: %d, want 413", got)
	}
	if got := post(turn + "\n"); got != http.StatusOK {
		t.Fatalf("one value and a newline: %d, want 200", got)
	}
}
