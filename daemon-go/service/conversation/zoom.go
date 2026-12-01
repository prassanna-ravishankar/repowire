package conversation

// Chatter and All (#740 step 1b). Chatter is Direct plus what a Direct item
// set off: peer-to-peer messages and ask stages linked to it by correlation
// id or in_reply_to, up to three hops. All is everything about the peer,
// merged by time, with the type filter.

import (
	"sort"
	"strings"

	"github.com/repowire/repowire/daemon-go/state"
)

// Trace is one delivery-trace stage; Event is one journal event.
type (
	Trace = state.ActivityTrace
	Event = state.ActivityEvent
)

// AskFlowStages are the trace stages that change an ask's state: type
// ask_flow. Every other stage is type delivery.
var AskFlowStages = []string{"delegated", "reassigned", "cancelled", "nudged", "acked", "declined", "answered", "closed", "restored", "restore_failed", "pending_reply_lost"}

var askFlow = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range AskFlowStages {
		m[s] = true
	}
	return m
}()

// EventTypes maps the journal types shown at All to their filter type. The
// journal's mirrors of messages (ask, ack, notification, inbox_*) are left
// out: their records are items already.
var EventTypes = map[string]string{
	"peer_online": "peer", "peer_offline": "peer", "peer_renamed": "peer", "peer_reaped": "peer", "peer_contradiction": "peer",
	"job_state_changed": "system", "schedule_fired": "system", "schedule_failed": "system", "schedule_recovered": "system",
	"retention_swept": "system", "relay_connected": "system", "relay_disconnected": "system", "daemon_started": "system",
	"chat_turn": "turn",
}

// MessageItem is a peer-to-peer message as an item.
func MessageItem(m *state.PeerMessage, look Lookup) Item {
	kind := "message"
	if m.Kind == "ask" {
		kind = "ask"
	}
	it := Item{
		ID: m.ID, Source: "message", Kind: kind, Type: "message",
		Peer: m.FromPeerID, PeerName: m.FromName,
		From: party(m.FromPeerID, m.FromName, look), To: party(m.PeerID, m.PeerName, look),
		Excerpt: Excerpt(m.Text), CreatedAt: m.CreatedAt,
		CorrelationID: m.CorrelationID, ThreadID: m.CorrelationID, InReplyTo: m.InReplyTo,
	}
	if fromHuman(m, look) {
		it.From, it.Peer, it.PeerName = humanParty(look), m.PeerID, it.To.Name
		it.Surface = Surface(firstNonEmpty(m.Surface, legacySurface(m.FromName)))
	}
	return it
}

// HumanCopy reports whether a peer message is from or to the human: its
// inbox item is the record, so Chatter and All leave the copy out (the same
// way EventTypes leaves out the journal's mirrors).
func HumanCopy(m *state.PeerMessage, look Lookup) bool {
	human := look.Human()
	return human != "" && (m.FromPeerID == human || m.PeerID == human)
}

// fromHuman reports whether a message was the human's, including older rows
// sent through a surface that recorded no sender id ("dashboard"). Those have
// no inbox item, so they are shown, as the human's.
func fromHuman(m *state.PeerMessage, look Lookup) bool {
	if m.FromPeerID != "" {
		return look.IsHuman(m.FromPeerID)
	}
	return look.IsHuman(m.FromName)
}

// TraceItem is a trace stage as an activity item. Its conversation is the
// agent it involves: the recipient, or the sender when the recipient is the
// human (empty when neither is known; the caller places it by its anchor).
func TraceItem(t Trace, look Lookup) Item {
	typ := "delivery"
	if askFlow[t.Stage] {
		typ = "ask_flow"
	}
	peer := t.PeerID
	if peer == "" || look.IsHuman(peer) {
		peer = t.FromPeerID
		if look.IsHuman(peer) {
			peer = ""
		}
	}
	it := Item{
		ID: "tr-" + t.ID, Source: "event", Kind: "activity", Type: typ,
		Peer: peer, PeerName: name(peer, look),
		From: traceParty(t.FromPeerID, look), To: traceParty(t.PeerID, look),
		Excerpt: strings.TrimSpace(t.Kind + " " + t.Stage), CreatedAt: t.TS, State: t.Status,
		ThreadID: t.TraceID,
	}
	if t.Kind == "ask" {
		it.CorrelationID = t.TraceID
	}
	return it
}

// EventItem is a journal event as an item; false for a type All leaves out.
func EventItem(e Event) (Item, bool) {
	typ, ok := EventTypes[e.Type]
	if !ok {
		return Item{}, false
	}
	kind := "activity"
	excerpt := strings.ReplaceAll(e.Type, "_", " ")
	if e.Text != "" {
		excerpt = Excerpt(e.Text)
	}
	return Item{
		ID: "ev-" + e.ID, Source: "event", Kind: kind, Type: typ,
		Peer: e.PeerID, PeerName: e.PeerName,
		From: Party{PeerID: e.PeerID, Name: e.PeerName}, Excerpt: excerpt, CreatedAt: e.At,
	}, true
}

// traceParty is a trace's party, the human for a surface it recorded.
func traceParty(id string, look Lookup) Party {
	if id != "" && look.IsHuman(id) {
		return humanParty(look)
	}
	return party(id, id, look)
}

// legacySurface is the surface an older row's sender name was.
func legacySurface(name string) string {
	switch name {
	case "dashboard", "telegram", "slack":
		return name
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func name(id string, look Lookup) string {
	if n, _, ok := look.Peer(id); ok {
		return n
	}
	return id
}

// Linked keys a Direct page's thread: its items' ids and correlation ids.
type Linked struct {
	Refs   map[string]string // id or correlation id -> the Direct item it hangs off
	Anchor map[string]string // linked item id -> its Direct item
}

// LinkSeed starts a Chatter link set from the Direct items of a page.
func LinkSeed(direct []Item) Linked {
	l := Linked{Refs: map[string]string{}, Anchor: map[string]string{}}
	for _, it := range direct {
		l.Refs[it.ID] = it.ID
		if it.CorrelationID != "" {
			if _, ok := l.Refs[it.CorrelationID]; !ok {
				l.Refs[it.CorrelationID] = it.ID
			}
		}
	}
	return l
}

// Copies links the peer-message copies of the human's own Direct items (a
// recipient only knows the copy's msg- id) to those items, by delivery id.
func (l Linked) Copies(direct []Item, copies []state.PeerMessage) {
	byDelivery := map[string]string{}
	for _, it := range direct {
		if it.Delivery != "" {
			byDelivery[it.Delivery] = it.ID
		}
	}
	for _, m := range copies {
		if id := byDelivery[m.TraceID]; id != "" && m.TraceID != "" {
			l.Refs[m.ID] = id
		}
	}
}

// Deliveries is the delivery ids of the human's own Direct items.
func Deliveries(direct []Item) []string {
	var out []string
	for _, it := range direct {
		if it.Delivery != "" {
			out = append(out, it.Delivery)
		}
	}
	return out
}

// Link adds messages that name a linked id or correlation id (one hop) and
// reports whether any were new; callers repeat it up to three times.
func (l Linked) Link(msgs []state.PeerMessage) bool {
	grew := false
	for i := range msgs {
		m := &msgs[i]
		if _, done := l.Anchor[m.ID]; done {
			continue
		}
		anchor := l.Refs[m.CorrelationID]
		if anchor == "" {
			anchor = l.Refs[m.InReplyTo]
		}
		if anchor == "" {
			continue
		}
		l.Anchor[m.ID] = anchor
		l.Refs[m.ID] = anchor
		if m.CorrelationID != "" {
			if _, ok := l.Refs[m.CorrelationID]; !ok {
				l.Refs[m.CorrelationID] = anchor
			}
		}
		grew = true
	}
	return grew
}

// Keys is every linked id and correlation id, for the next lookup.
func (l Linked) Keys() []string {
	out := make([]string, 0, len(l.Refs))
	for k := range l.Refs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Chatter merges a Direct page with its linked messages and ask stages,
// oldest first. Linked items carry their Direct item as direct_anchor and
// belong to its conversation.
func Chatter(direct []Item, l Linked, msgs []state.PeerMessage, traces []Trace, look Lookup) []Item {
	byID := map[string]Item{}
	for _, it := range direct {
		byID[it.ID] = it
	}
	place := func(it Item, anchor string) Item {
		if d, ok := byID[anchor]; ok {
			it.Peer, it.PeerName, it.DirectAnchor = d.Peer, d.PeerName, d.ID
			if d.ThreadID != "" {
				it.ThreadID = d.ThreadID
			}
		}
		return it
	}
	out := append([]Item{}, direct...)
	for i := range msgs {
		if HumanCopy(&msgs[i], look) {
			continue
		}
		if anchor, ok := l.Anchor[msgs[i].ID]; ok {
			out = append(out, place(MessageItem(&msgs[i], look), anchor))
		}
	}
	for _, t := range traces {
		if anchor := l.Refs[t.TraceID]; anchor != "" && askFlow[t.Stage] {
			out = append(out, place(TraceItem(t, look), anchor))
		}
	}
	SortOldestFirst(out)
	return out
}

// SortOldestFirst orders items by time, then id.
func SortOldestFirst(items []Item) {
	sort.SliceStable(items, func(a, b int) bool {
		if items[a].CreatedAt != items[b].CreatedAt {
			return items[a].CreatedAt < items[b].CreatedAt
		}
		return items[a].ID < items[b].ID
	})
}

// AnchorAll sets direct_anchor on every non-Direct item of an All page (in
// order, oldest first): the Direct item it is linked to, as at Chatter, else
// the nearest earlier one. msgs are the page's peer messages, for the links,
// and copies the human items' message copies. An item with no conversation
// of its own takes its anchor's.
func AnchorAll(items []Item, msgs, copies []state.PeerMessage) {
	var direct []Item
	byID := map[string]Item{}
	for _, it := range items {
		if it.Source == "inbox" {
			direct = append(direct, it)
			byID[it.ID] = it
		}
	}
	l := LinkSeed(direct)
	l.Copies(direct, copies)
	for hop := 0; hop < 3 && l.Link(msgs); hop++ {
	}
	current := ""
	for i := range items {
		it := &items[i]
		if it.Source == "inbox" {
			current = it.ID
			continue
		}
		if it.DirectAnchor == "" {
			it.DirectAnchor = l.Anchor[it.ID]
		}
		if it.DirectAnchor == "" && it.Source == "event" && it.ThreadID != "" {
			it.DirectAnchor = l.Refs[it.ThreadID]
		}
		if it.DirectAnchor == "" {
			it.DirectAnchor = current
		}
	}
	// Items before the page's first Direct item hang off the nearest later
	// one; an item with no conversation of its own takes its anchor's.
	next := ""
	for i := len(items) - 1; i >= 0; i-- {
		it := &items[i]
		if it.Source == "inbox" {
			next = it.ID
			continue
		}
		if it.DirectAnchor == "" {
			it.DirectAnchor = next
		}
		if it.Peer == "" {
			if d, ok := byID[it.DirectAnchor]; ok {
				it.Peer, it.PeerName = d.Peer, d.PeerName
			}
		}
	}
}

// FilterTypes keeps items whose type is in types (all when types is empty).
func FilterTypes(items []Item, types map[string]bool) []Item {
	if len(types) == 0 {
		return items
	}
	out := items[:0]
	for _, it := range items {
		if types[it.Type] {
			out = append(out, it)
		}
	}
	return out
}
