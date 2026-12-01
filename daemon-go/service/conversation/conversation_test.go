package conversation

import (
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/state"
)

type fakeLook struct{ open map[string]bool }

func (fakeLook) Human() string { return "h" }
func (fakeLook) Peer(id string) (string, string, bool) {
	names := map[string][2]string{"a": {"alpha", "orchestrator"}, "b": {"beta", "agent"}}
	if n, ok := names[id]; ok {
		return n[0], n[1], true
	}
	return "", "", false
}
func (l fakeLook) OpenAsk(item *state.InboxItem) bool { return l.open[item.ID] }

func in(id, kind, from, cid string) state.InboxItem {
	return state.InboxItem{ID: id, Direction: state.InboxIn, Kind: kind, FromPeerID: from, FromName: from, ToPeerID: "h", CorrelationID: cid, Text: "text " + id, CreatedAt: "2026-12-01T00:00:0" + id[len(id)-1:] + "Z"}
}

func TestDirectProjectsTheHumansItems(t *testing.T) {
	open := in("i1", "ask", "a", "ask-1")
	answered := in("i2", "ask", "a", "ask-2")
	answered.RepliedAt, answered.ReplyText, answered.ReplySurface = "2026-12-01T01:00:00Z", "go", "ios"
	note := in("i3", "notify", "a", "")
	note.Resolution, note.ResolvedBy, note.ReadAt = "resolved", "a", "x"
	out := state.InboxItem{ID: "o4", Direction: state.InboxOut, Kind: "ask", FromPeerID: "h", ToPeerID: "a", CorrelationID: "ask-4", Text: "hello", CreatedAt: "2026-12-01T00:00:04Z",
		Pushes: []state.InboxPush{{Surface: "dashboard"}}}
	choice := in("i5", "ask", "a", "ask-5")
	choice.Question = map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "y", "title": "Yes"}}}

	items := Direct([]state.InboxItem{open, answered, note, out, choice}, fakeLook{open: map[string]bool{"i1": true, "i5": true}})
	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if it := byID["i1"]; it.Kind != "ask" || it.State != "open" || it.Peer != "a" || it.PeerName != "alpha" || !it.Unread || it.From.Role != "orchestrator" || it.To.Name != "human" || it.QuestionKind != "text" {
		t.Fatalf("open ask = %+v", it)
	}
	if it := byID["i2"]; it.State != "answered" || it.Answer == nil || it.Answer.Text != "go" || it.Answer.Surface != "app" {
		t.Fatalf("answered ask = %+v", it)
	}
	if it := byID["i3"]; it.Kind != "message" || it.State != "resolved" || it.Resolution == nil || it.Resolution.ByName != "alpha" || it.Unread {
		t.Fatalf("resolved note = %+v", it)
	}
	if it := byID["o4"]; it.From.Name != "human" || it.To.Name != "alpha" || it.Surface != "web" || it.Peer != "a" || it.Unread {
		t.Fatalf("human's message = %+v", it)
	}
	if it := byID["i5"]; it.QuestionKind != "choice" || len(it.Options) != 1 || it.Options[0].Title != "Yes" {
		t.Fatalf("choice ask = %+v", it)
	}
}

// An answer from a delegate to the human's ask stays where the ask was asked;
// a reply to an item goes where that item is.
func TestDirectPlacesItemsUnderTheirThreadRoot(t *testing.T) {
	asked := state.InboxItem{ID: "o1", Direction: state.InboxOut, Kind: "ask", FromPeerID: "h", ToPeerID: "a", CorrelationID: "ask-1", CreatedAt: "2026-12-01T00:00:01Z"}
	delegate := in("i2", "answer", "b", "ask-1")
	reply := in("i3", "notify", "b", "")
	reply.InReplyTo = "o1"
	items := Direct([]state.InboxItem{asked, delegate, reply}, fakeLook{})
	for _, it := range items {
		if it.Peer != "a" {
			t.Fatalf("%s placed in %s, want a (the thread root's peer)", it.ID, it.Peer)
		}
	}
	if items[1].From.Name != "beta" || items[1].ThreadID != "ask-1" {
		t.Fatalf("delegate's answer = %+v", items[1])
	}
}

func TestExcerptAndSurface(t *testing.T) {
	if got := Excerpt("a\n\n b   c"); got != "a b c" {
		t.Fatalf("excerpt = %q", got)
	}
	long := strings.Repeat("x", ExcerptLen+10)
	if got := Excerpt(long); len([]rune(got)) != ExcerptLen || !strings.HasSuffix(got, "…") {
		t.Fatalf("long excerpt = %d runes", len([]rune(got)))
	}
	for in, want := range map[string]string{"ios": "app", "dashboard": "web", "telegram": "telegram", "api": ""} {
		if got := Surface(in); got != want {
			t.Fatalf("Surface(%s) = %q", in, got)
		}
	}
}

// Links grow hop by hop from a Direct page; AnchorAll hangs each activity on
// the nearest earlier Direct item.
func TestLinksAndAnchors(t *testing.T) {
	direct := []Item{{ID: "i1", Source: "inbox", CorrelationID: "ask-h", CreatedAt: "1"}}
	l := LinkSeed(direct)
	hop1 := []state.PeerMessage{{ID: "m1", InReplyTo: "ask-h", CorrelationID: "ask-sub", CreatedAt: "2"}}
	hop2 := []state.PeerMessage{{ID: "m2", CorrelationID: "ask-sub", Kind: "reply", CreatedAt: "3"}, {ID: "mx", CorrelationID: "ask-other", CreatedAt: "3"}}
	if !l.Link(hop1) || !l.Link(hop2) || l.Link(hop2) {
		t.Fatal("links did not grow then settle")
	}
	if l.Anchor["m1"] != "i1" || l.Anchor["m2"] != "i1" || l.Anchor["mx"] != "" {
		t.Fatalf("anchors = %+v", l.Anchor)
	}
	items := Chatter(direct, l, append(hop1, hop2...), []Trace{{ID: "t1", TraceID: "ask-sub", Kind: "ask", Stage: "closed", TS: "4"}, {ID: "t2", TraceID: "ask-sub", Kind: "ask", Stage: "routed", TS: "4"}}, fakeLook{})
	if len(items) != 4 || items[3].ID != "tr-t1" || items[3].DirectAnchor != "i1" {
		t.Fatalf("chatter = %+v", items)
	}
	page := []Item{{ID: "e0", Source: "event", CreatedAt: "0"}, {ID: "i1", Source: "inbox", CreatedAt: "1"}, {ID: "e2", Source: "event", CreatedAt: "2"}}
	AnchorAll(page, "")
	if page[0].DirectAnchor != "" || page[2].DirectAnchor != "i1" {
		t.Fatalf("anchors = %+v", page)
	}
}
