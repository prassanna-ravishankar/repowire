package conversation

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/repowire/repowire/daemon-go/state"
)

type fakeLook struct{ open map[string]bool }

func (fakeLook) Human() string { return "h" }

func (fakeLook) Label(id string) string {
	return map[string]string{"a": "Orchestrator", "b": "Beta"}[id]
}

func (fakeLook) IsHuman(id string) bool { return id == "h" || id == "dashboard" }
func (fakeLook) Peer(id string) (string, string, bool) {
	names := map[string][2]string{"a": {"alpha", "orchestrator"}, "b": {"beta", "agent"}}
	if n, ok := names[id]; ok {
		return n[0], n[1], true
	}
	return "", "", false
}
func (l fakeLook) OpenAsk(item *state.InboxItem) bool { return l.open[item.ID] }
func (l fakeLook) SendState(item *state.InboxItem) string {
	if l.open[item.ID] {
		return "open"
	}
	return ""
}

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
	choice.Question = map[string]any{"kind": "choice", "scope": "tool_permission", "options": []any{map[string]any{"id": "y", "title": "Yes", "description": "run it once"}}}

	items := Direct([]state.InboxItem{open, answered, note, out, choice}, nil, fakeLook{open: map[string]bool{"i1": true, "i5": true}})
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
	if it := byID["i5"]; it.QuestionKind != "choice" || it.QuestionScope != "tool_permission" || len(it.Options) != 1 || it.Options[0].Title != "Yes" || it.Options[0].Description != "run it once" {
		t.Fatalf("choice ask = %+v", it)
	}
}

// Every item is placed under its thread root: a delegate's answer to the
// human's ask where the ask was asked, a reply (by item id or by correlation
// id) where its parent is. Placement covers all items at once, so it never
// depends on a page; a cycle stops at its oldest item.
func TestPlaceUsesTheThreadRoot(t *testing.T) {
	rows := []state.InboxIndexRow{
		{ID: "o1", Direction: state.InboxOut, Kind: "ask", ToPeerID: "a", CorrelationID: "ask-1", CreatedAt: "1"},
		{ID: "i2", Direction: state.InboxIn, Kind: "answer", FromPeerID: "b", CorrelationID: "ask-1", CreatedAt: "2"},
		{ID: "i3", Direction: state.InboxIn, Kind: "notify", FromPeerID: "b", InReplyTo: "o1", CreatedAt: "3"},
		{ID: "i4", Direction: state.InboxIn, Kind: "notify", FromPeerID: "c", InReplyTo: "ask-1", CreatedAt: "4"},
		{ID: "i5", Direction: state.InboxIn, Kind: "notify", FromPeerID: "b", CreatedAt: "5"},
		{ID: "x6", Direction: state.InboxIn, Kind: "notify", FromPeerID: "a", InReplyTo: "x7", CreatedAt: "6"},
		{ID: "x7", Direction: state.InboxIn, Kind: "notify", FromPeerID: "b", InReplyTo: "x6", CreatedAt: "7"},
	}
	place := Place(rows)
	for id, want := range map[string]string{"o1": "a", "i2": "a", "i3": "a", "i4": "a", "i5": "b", "x6": "a", "x7": "a"} {
		if place[id] != want {
			t.Errorf("%s placed in %s, want %s", id, place[id], want)
		}
	}
	items := Direct([]state.InboxItem{{ID: "i2", Direction: state.InboxIn, Kind: "answer", FromPeerID: "b", CorrelationID: "ask-1"}}, place, fakeLook{})
	if items[0].Peer != "a" || items[0].From.Name != "beta" || items[0].ThreadID != "ask-1" {
		t.Fatalf("delegate's answer = %+v", items[0])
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
	items := Chatter(direct, l, append(hop1, hop2...), []Trace{{ID: "t1", TraceID: "ask-sub", Kind: "ask", Stage: "nudged", TS: "4"}, {ID: "t2", TraceID: "ask-sub", Kind: "ask", Stage: "routed", TS: "4"}}, fakeLook{})
	if len(items) != 4 || items[3].ID != "tr-t1" || items[3].DirectAnchor != "i1" {
		t.Fatalf("chatter = %+v", items)
	}
	page := []Item{{ID: "e0", Source: "event", CreatedAt: "0"}, {ID: "i1", Source: "inbox", CreatedAt: "1"}, {ID: "e2", Source: "event", CreatedAt: "2"}}
	AnchorAll(page, nil, nil)
	if page[0].DirectAnchor != "i1" || page[2].DirectAnchor != "i1" {
		t.Fatalf("anchors = %+v", page)
	}
}

// Older rows sent through the web recorded no sender id, only "dashboard":
// they read as the human's message in the recipient's conversation; a trace
// that recorded "dashboard" names the human; an item before any Direct item
// hangs off the next one.
func TestLegacyHumanRowsAndLeadingAnchors(t *testing.T) {
	look := fakeLook{}
	m := MessageItem(&state.PeerMessage{ID: "m1", Kind: "ask", FromName: "dashboard", PeerID: "a", PeerName: "alpha", Text: "q"}, look)
	if m.From.Role != "human" || m.Peer != "a" || m.Surface != "web" {
		t.Fatalf("legacy web message = %+v", m)
	}
	tr, shown := TraceItem(Trace{ID: "t1", TraceID: "ask-1", Kind: "ask", Stage: "queued", PeerID: "a", FromPeerID: "dashboard"}, look)
	if !shown || tr.From.Role != "human" || tr.Peer != "a" || tr.Excerpt != "queued for its next turn" {
		t.Fatalf("legacy trace = %+v", tr)
	}
	if _, shown := TraceItem(Trace{ID: "t2", TraceID: "ask-1", Kind: "ask", Stage: "created", PeerID: "a"}, look); shown {
		t.Fatal("an internal stage is shown")
	}
	page := []Item{{ID: "e0", Source: "event", CreatedAt: "0"}, {ID: "i1", Source: "inbox", Peer: "a", CreatedAt: "1"}}
	AnchorAll(page, nil, nil)
	if page[0].DirectAnchor != "i1" || page[0].Peer != "a" {
		t.Fatalf("leading item = %+v", page[0])
	}
}

// An agent with no name recorded and none the daemon knows has an empty
// peer_name, never its id, local or on another machine.
func TestPeerNameNeverAnID(t *testing.T) {
	item := &state.InboxItem{FromPeerID: "repow-gone-1", ToPeerID: "human-id"}
	for _, peer := range []string{"repow-gone-1", "repow-other-2", "remote:desk:p-9"} {
		if got := peerName(peer, item, fakeLook{}); got != "" {
			t.Fatalf("peerName(%q) = %q, want empty", peer, got)
		}
	}
	item.FromName = "dave"
	if got := peerName("repow-gone-1", item, fakeLook{}); got != "dave" {
		t.Fatalf("recorded name = %q", got)
	}
}

// A Direct item carries its whole body as text up to TextCap bytes, cut at
// a rune boundary beyond that with text_cut; the excerpt is unchanged.
func TestDirectItemsCarryTheirText(t *testing.T) {
	short := "line one\n\n**bold** and `code`"
	long := strings.Repeat("é", TextCap) // 2 bytes a rune: the cap falls inside a rune
	items := Direct([]state.InboxItem{
		{ID: "i1", Direction: state.InboxIn, Kind: "notify", FromPeerID: "b", ToPeerID: "h", Text: short, CreatedAt: "1"},
		{ID: "i2", Direction: state.InboxIn, Kind: "notify", FromPeerID: "b", ToPeerID: "h", Text: long, CreatedAt: "2"},
	}, map[string]string{}, fakeLook{})
	if items[0].Text != short || items[0].TextCut || items[0].Excerpt != Excerpt(short) {
		t.Fatalf("short item = %+v", items[0])
	}
	if !items[1].TextCut || len(items[1].Text) > TextCap || !utf8.ValidString(items[1].Text) || len(items[1].Text) != TextCap {
		t.Fatalf("long item: cut=%v len=%d valid=%v", items[1].TextCut, len(items[1].Text), utf8.ValidString(items[1].Text))
	}
	if got, cut := Body(strings.Repeat("a", TextCap)); cut || len(got) != TextCap {
		t.Fatalf("exactly the cap: cut=%v len=%d", cut, len(got))
	}
	if got, cut := Body("x" + strings.Repeat("é", TextCap/2)); !cut || len(got) != TextCap-1 || !utf8.ValidString(got) {
		t.Fatalf("cap inside a rune: cut=%v len=%d", cut, len(got))
	}
}

// A transcript turn has no recipient, so no `to`; peer events read in
// plain words; internal events are never items.
func TestEventItemsArePlain(t *testing.T) {
	turn, ok := EventItem(Event{ID: "1", Type: "chat_turn", PeerID: "a", PeerName: "alpha", Text: "**Did** it", At: "1"}, fakeLook{})
	if !ok || turn.To != nil || turn.Excerpt != "Did it" {
		t.Fatalf("turn = %+v", turn)
	}
	raw, _ := json.Marshal(turn)
	if strings.Contains(string(raw), `"to"`) {
		t.Fatalf("turn json has to: %s", raw)
	}
	if on, ok := EventItem(Event{ID: "2", Type: "peer_online", PeerID: "a", At: "1"}, fakeLook{}); !ok || on.Excerpt != "came online" || on.Type != "peer" {
		t.Fatalf("peer_online = %+v", on)
	}
	if off, _ := EventItem(Event{ID: "3", Type: "peer_offline", At: "1"}, fakeLook{}); off.Excerpt != "went offline" {
		t.Fatalf("peer_offline = %+v", off)
	}
	for _, typ := range []string{"peer_contradiction", "retention_swept", "inbox_read", "ask"} {
		if _, ok := EventItem(Event{ID: "4", Type: typ, At: "1"}, fakeLook{}); ok {
			t.Fatalf("%s is shown", typ)
		}
	}
	// The human's own presence is not shown; an agent's names its role.
	if _, ok := EventItem(Event{ID: "5", Type: "peer_online", PeerID: "h", PeerName: "human", At: "1"}, fakeLook{}); ok {
		t.Fatal("the human's presence is shown")
	}
	if on, _ := EventItem(Event{ID: "6", Type: "peer_online", PeerID: "a", PeerName: "alpha", At: "1"}, fakeLook{}); on.From.Role != "orchestrator" || on.From.Name != "alpha" {
		t.Fatalf("agent presence from = %+v", on.From)
	}
	if !Queued("pending") || Queued("created") {
		t.Fatal("pending is the queued stage")
	}
	if DefaultTypes["peer"] || DefaultTypes["system"] || !DefaultTypes["message"] || !DefaultTypes["turn"] {
		t.Fatalf("default types = %v", DefaultTypes)
	}
}

// A send whose delivery is uncertain carries it into the conversation as
// delivery and delivery_warning; one without carries neither (#1435).
func TestAnUncertainSendCarriesItsCaveat(t *testing.T) {
	items := Direct([]state.InboxItem{
		{ID: "i1", Direction: state.InboxOut, Kind: "notify", TraceID: "notif-1", FromPeerID: "h", ToPeerID: "remote:beta:bob", ToName: "bob@beta", Text: "hi",
			Delivery: state.DeliveryUncertain, DeliveryWarning: "delivery to bob@beta is uncertain; do not resend"},
		{ID: "i2", Direction: state.InboxOut, Kind: "notify", TraceID: "notif-2", FromPeerID: "h", ToPeerID: "remote:beta:bob", ToName: "bob@beta", Text: "fine"},
	}, nil, fakeLook{})
	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	raw, _ := json.Marshal(byID["i1"])
	if !strings.Contains(string(raw), `"delivery":"uncertain"`) || !strings.Contains(string(raw), `"delivery_warning":"delivery to bob@beta is uncertain; do not resend"`) {
		t.Fatalf("uncertain send = %s", raw)
	}
	raw, _ = json.Marshal(byID["i2"])
	if strings.Contains(string(raw), `"delivery`) {
		t.Fatalf("plain send = %s", raw)
	}
}

// A queued copy that expired or was lost reads as not delivered; one dropped
// because its ask moved or closed is not shown, as the move or close is
// (#1438).
func TestAQueuedCopyThatLeftUnreadReadsAsNotDelivered(t *testing.T) {
	look := fakeLook{}
	for _, stage := range []string{"expired", "lost"} {
		if it, shown := TraceItem(Trace{ID: "t-" + stage, TraceID: "n-1", Kind: "notify", Stage: stage, PeerID: "a"}, look); !shown || it.Excerpt != "not delivered" {
			t.Fatalf("%s = %+v %v", stage, it, shown)
		}
	}
	if _, shown := TraceItem(Trace{ID: "t-dropped", TraceID: "ask-1", Kind: "ask", Stage: "dropped", Status: "ok", PeerID: "a", Reason: "reassigned"}, look); shown {
		t.Fatal("a copy dropped by a move is shown")
	}
	for _, reason := range []string{"queue_cap", "peer_not_addressable"} {
		if it, shown := TraceItem(Trace{ID: "t-" + reason, TraceID: "n-1", Kind: "notify", Stage: "dropped", Status: "fail", PeerID: "a", Reason: reason}, look); !shown || it.Excerpt != "not delivered" {
			t.Fatalf("dropped for %s = %+v %v", reason, it, shown)
		}
	}
}
