package conversation

// Chatter and All (#740 step 1b). Chatter is Direct plus what a Direct item
// set off: peer-to-peer messages and ask stages linked to it by correlation
// id or in_reply_to, up to three hops. All is everything about the peer,
// merged by time, with the type filter.

import (
	"sort"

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
		Peer: m.FromPeerID, PeerName: m.FromName, PeerLabel: look.Label(m.FromPeerID),
		From: party(m.FromPeerID, m.FromName, look), To: partyPtr(party(m.PeerID, m.PeerName, look)),
		Excerpt: Excerpt(m.Text), CreatedAt: m.CreatedAt,
		CorrelationID: m.CorrelationID, ThreadID: m.CorrelationID, InReplyTo: m.InReplyTo,
	}
	it.Text, it.TextCut = Body(m.Text)
	if fromHuman(m, look) {
		it.From, it.Peer, it.PeerName, it.PeerLabel = humanParty(look), m.PeerID, it.To.Name, it.To.Label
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

// traceLabels are the trace stages a human ever sees, in plain words. A
// delivery shows as state on its message (as at Direct), so a delivery row
// appears only when it needs attention; an ask's outcome is state on the ask
// too, so ask_flow rows are the moves someone made. Every other stage
// (created, routed, route_decision, route_shadow, resolved_peer,
// thread_input_accepted, inbox_*, ...) is internal and never shown.
var traceLabels = map[string]string{
	"pending": "queued for its next turn", "queued": "queued for its next turn", "deferred": "queued for its next turn", "remote_queued": "queued for its next turn",
	"send_failed": "not delivered", "not_delivered": "not delivered", "undelivered": "not delivered", "route_failed": "not delivered",
	"no_connection": "not delivered", "injection_failed": "not delivered", "delivery_parked": "not delivered",
	"uncertain": "not delivered", "restore_failed": "not delivered", "pending_reply_lost": "not delivered",
	// A queued copy that left the queue unread (#1438). A drop is one only
	// when recorded failed (state.FailedDrop): a move or a close drops the
	// old holder's copy, and says so itself.
	"expired": "not delivered", "lost": "not delivered",
	"delegated": "handed to another agent", "reassigned": "reassigned", "nudged": "nudged", "cancelled": "withdrawn",
}

// TraceStages are the stages TraceItem shows as a type the reader wants, so
// a page's limit counts only rows it can show (#1443).
func TraceStages(want func(typ string) bool) state.TraceStages {
	var out state.TraceStages
	for stage := range traceLabels {
		typ := "delivery"
		if askFlow[stage] {
			typ = "ask_flow"
		}
		if want(typ) {
			out.Shown = append(out.Shown, stage)
		}
	}
	sort.Strings(out.Shown)
	if want("delivery") {
		out.OnFail = []string{"dropped"} // a failed drop is "not delivered"
	}
	return out
}

// Queued reports whether a trace stage is a delivery waiting for its
// recipient; the caller shows it only while the trace has not settled.
func Queued(stage string) bool { return traceLabels[stage] == "queued for its next turn" }

// TraceItem is a trace stage as an activity item, false for a stage no human
// sees (traceLabels). Its conversation is the agent it involves: the
// recipient, or the sender when the recipient is the human (empty when
// neither is known; the caller places it by its anchor).
func TraceItem(t Trace, look Lookup) (Item, bool) {
	label, shown := traceLabels[t.Stage]
	if t.Stage == "dropped" && t.Status == "fail" {
		label, shown = "not delivered", true
	}
	if !shown {
		return Item{}, false
	}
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
		Peer: peer, PeerName: name(peer, look), PeerLabel: look.Label(peer),
		From: traceParty(t.FromPeerID, look), Excerpt: label, CreatedAt: t.TS, State: t.Status,
		ThreadID: t.TraceID,
	}
	if t.PeerID != "" {
		it.To = partyPtr(traceParty(t.PeerID, look))
	}
	if t.Kind == "ask" {
		it.CorrelationID = t.TraceID
	}
	return it, true
}

func partyPtr(p Party) *Party { return &p }

// eventLabels are the journal events a human sees under the Peers and
// System filters, in plain words; a type with no label shows its own text
// (a job's or a schedule's note, a transcript turn). peer_contradiction and
// retention_swept are internal and never shown.
var eventLabels = map[string]string{
	"peer_online": "came online", "peer_offline": "went offline", "peer_renamed": "was renamed", "peer_reaped": "was removed",
	"relay_connected": "relay connected", "relay_disconnected": "relay disconnected", "daemon_started": "daemon started",
}

var eventHidden = map[string]bool{"peer_contradiction": true, "retention_swept": true}

// DefaultTypes are the types All shows when the filter names none: the
// conversation (messages, turns) and what needs attention (delivery and
// ask_flow rows, which are attention or a person's move only). Peer and
// system events show under their own filters.
var DefaultTypes = map[string]bool{"message": true, "turn": true, "delivery": true, "ask_flow": true}

// EventItem is a journal event as an item; false for a type All leaves out.
// The human's own presence (a surface connecting) is not shown: it is not
// part of a conversation with an agent.
func EventItem(e Event, look Lookup) (Item, bool) {
	typ, ok := EventTypes[e.Type]
	if !ok || eventHidden[e.Type] || (typ == "peer" && e.PeerID != "" && look.IsHuman(e.PeerID)) {
		return Item{}, false
	}
	kind := "activity"
	excerpt, labelled := eventLabels[e.Type]
	if !labelled {
		if e.Text == "" {
			return Item{}, false
		}
		excerpt = Excerpt(e.Text)
	}
	return Item{
		ID: "ev-" + e.ID, Source: "event", Kind: kind, Type: typ,
		Peer: e.PeerID, PeerName: e.PeerName, PeerLabel: look.Label(e.PeerID),
		From: party(e.PeerID, e.PeerName, look), Excerpt: excerpt, CreatedAt: e.At,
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
			if it, shown := TraceItem(t, look); shown {
				out = append(out, place(it, anchor))
			}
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
