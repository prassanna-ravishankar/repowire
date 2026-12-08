package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

func getList(t *testing.T, u string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// walkList follows next_cursor and returns every row's id field.
func walkList(t *testing.T, base string, q url.Values, rowsKey, idKey string) []string {
	t.Helper()
	var ids []string
	for page := 0; page < 50; page++ {
		code, body := getList(t, base+"?"+q.Encode())
		if code != http.StatusOK {
			t.Fatalf("%s page %d: %d %v", q.Encode(), page, code, body)
		}
		next, ok := body["next_cursor"]
		if !ok {
			t.Fatalf("%s: a paged response must carry next_cursor", q.Encode())
		}
		for _, r := range body[rowsKey].([]any) {
			ids = append(ids, r.(map[string]any)[idKey].(string))
		}
		if next == nil {
			return ids
		}
		q.Set("cursor", next.(string))
	}
	t.Fatal("no end")
	return nil
}

func TestInboxListPages(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	for i := 0; i < 7; i++ {
		ts := fmt.Sprintf("2026-11-30T0%d:00:00.000Z", i/2) // pairs share created_at
		if err := s.store.InsertInboxItem(ctx, &state.InboxItem{Kind: "notify", FromName: "a", Text: fmt.Sprint(i), CreatedAt: ts}); err != nil {
			t.Fatal(err)
		}
	}
	base := s.srv.URL + "/inbox"
	_, all := getList(t, base+"?limit=100")
	var want []string
	for _, it := range all["items"].([]any) {
		want = append(want, it.(map[string]any)["id"].(string))
	}
	if len(want) != 7 || all["next_cursor"] != nil {
		t.Fatalf("one big page: %d items, next %v", len(want), all["next_cursor"])
	}
	if got := walkList(t, base, url.Values{"limit": {"2"}}, "items", "id"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("walk: %v, want %v", got, want)
	}
	// Without limit or cursor: as before, newest 50, no next_cursor.
	if _, body := getList(t, base); len(body["items"].([]any)) != 7 {
		t.Fatalf("unpaged: %v", body)
	} else if _, ok := body["next_cursor"]; ok {
		t.Fatal("unpaged response must not carry next_cursor")
	}
	// A surface's list keeps its own order: limit does not page it, and a
	// cursor is refused.
	if _, body := getList(t, base+"?surface=telegram&limit=1"); body["next_cursor"] != nil || hasKey(body, "next_cursor") {
		t.Fatalf("surface list with limit: %v", body)
	}
	for _, q := range []string{"?surface=telegram&cursor=x", "?through_ref=5&cursor=x", "?cursor=bad"} {
		if code, _ := getList(t, base+q); code != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", q, code)
		}
	}
}

func hasKey(m map[string]any, k string) bool { _, ok := m[k]; return ok }

func TestMessageListPages(t *testing.T) {
	ctx := context.Background()
	h := newTestHub(t)
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	messages := service.NewMessages(store)
	h.WithMessages(messages)
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	path := "/work/beta"
	id, name, err := h.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "1", Backend: proto.AgentCodex, Role: proto.RoleAgent, Path: &path})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		ts := fmt.Sprintf("2026-11-30T0%d:00:00.000Z", i/2)
		if err := store.InsertPeerMessage(ctx, &state.PeerMessage{Kind: state.MessageNotify, PeerID: string(id), PeerName: string(name), FromName: "alpha", Text: fmt.Sprint(i), CreatedAt: ts}); err != nil {
			t.Fatal(err)
		}
	}
	base := srv.URL + "/messages"
	_, all := getList(t, base+"?peer="+string(id)+"&limit=100")
	var want []string
	for _, m := range all["messages"].([]any) {
		want = append(want, m.(map[string]any)["message_id"].(string))
	}
	if got := walkList(t, base, url.Values{"peer": {string(id)}, "limit": {"2"}}, "messages", "message_id"); len(want) != 5 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("walk: %v, want %v", got, want)
	}
	if _, body := getList(t, base+"?peer="+string(id)); hasKey(body, "next_cursor") || len(body["messages"].([]any)) != 5 {
		t.Fatalf("unpaged: %v", body)
	}
	if code, _ := getList(t, base+"?peer="+string(id)+"&cursor=bad"); code != http.StatusBadRequest {
		t.Fatalf("bad cursor: %d, want 400", code)
	}
}
