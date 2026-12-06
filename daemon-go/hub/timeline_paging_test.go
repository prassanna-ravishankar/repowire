package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// The timeline pages back with before/next_before: each page is the newest
// limit items older than the cursor, pages neither overlap nor skip, and the
// oldest page carries no cursor.
func TestPeerTimelinePagesOlderItems(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	path, circle := t.TempDir(), "default"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "worker", Path: &path, Backend: proto.AgentClaudeCode, Circle: &circle})
	var peer RegisterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &peer); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	for _, turn := range []string{"a0", "a1", "a2", "a3", "a4", "a5", "a6"} {
		h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer_id": peer.PeerID, "peer": "worker", "role": "assistant", "text": turn, "session_id": "s1", "turn_id": turn})
	}
	type page struct {
		Items      []timelineItem `json:"items"`
		NextBefore *string        `json:"next_before"`
	}
	read := func(query string) (page, int) {
		req := httptest.NewRequest(http.MethodGet, "/peers/"+peer.PeerID+"/timeline?"+query, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var p page
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		return p, rec.Code
	}
	turns := func(p page) string {
		var ids []string
		for _, item := range p.Items {
			ids = append(ids, item.TurnID)
		}
		return strings.Join(ids, " ")
	}

	var got []string
	query := "limit=3"
	for i := 0; ; i++ {
		p, code := read(query)
		if code != http.StatusOK {
			t.Fatalf("page %d: %d", i, code)
		}
		got = append(got, turns(p))
		if p.NextBefore == nil {
			break
		}
		query = "limit=3&before=" + *p.NextBefore
	}
	if s := strings.Join(got, " | "); s != "a4 a5 a6 | a1 a2 a3 | a0" {
		t.Fatalf("pages = %s", s)
	}
	if p, _ := read("limit=10"); p.NextBefore != nil || turns(p) != "a0 a1 a2 a3 a4 a5 a6" {
		t.Fatalf("one page = %s, next = %v", turns(p), p.NextBefore)
	}
	if _, code := read("limit=3&before=not*base64"); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad cursor = %d, want 422", code)
	}
}

// Live events carry RFC3339Nano, which drops trailing zeros; history carries
// milliseconds. The sort key compares times, not their spellings.
func TestTimelineKeyOrdersTimesNotSpellings(t *testing.T) {
	ordered := []string{"2026-12-06T10:00:05Z", "2026-12-06T10:00:05.1234Z", "2026-12-06T10:00:05.12345Z", "2026-12-06T10:00:05.2Z", "2026-12-06T10:00:05.300Z", "2026-12-06T10:00:06Z"}
	for i := 1; i < len(ordered); i++ {
		a, b := timelineItem{Timestamp: ordered[i-1]}, timelineItem{Timestamp: ordered[i]}
		if timelineKey(a) >= timelineKey(b) {
			t.Fatalf("%s does not sort before %s", ordered[i-1], ordered[i])
		}
	}
}
