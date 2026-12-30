package hub

// Conversation events (#740 step 2, section 2a) on /events/stream. Both are
// small; a client pulls the item itself.
//
//	conversation_item {item_id, peer, kind, state, from_role, surface?, thread_id?, op: added|updated}
//	  one of the human's items was added, answered, read or resolved.
//	  from_role says whose it is ("human" for the human's own sends) and
//	  surface where it was written, so a surface can echo the human's sends
//	  from elsewhere without reading each item first.
//	activity_item {item_id, item_type, peer, thread_id?}
//	  a peer-to-peer message (thread_id: what it links to, for Chatter).
//
// Journal events shown at All (peer_online, chat_turn, ...) already stream as
// themselves; a client at All refreshes on those. Both signals are live-only
// (Registry.Publish): derived from durable records, they are not journaled.
//
// The event's own id and type are the stream's; the item's are item_id and
// item_type.
//
// They come from the records' owners (the inbox, through its registry events
// and its outbound hook, and the messages service) through hooks that only
// enqueue. One worker, started
// when there is work and gone when there is none, announces them in order:
// placing an item reads the inbox index, which must not run on the sender's
// path or under the registry lock.

import (
	"context"
	"fmt"
	"sync"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

type convAnnouncer struct {
	h       *Hub
	mu      sync.Mutex
	queue   []func(context.Context)
	running bool
	// hooked is the messages service already observed (WithMessages may
	// come before or after the routes are built).
	hooked *service.Messages
	// last is each item's last announced state, so one change reported
	// twice (two inbox_updated for one answer) is announced once. Touched
	// only by the worker. Duplicates arrive together, so it only needs the
	// recent items: it is cleared when it reaches lastCap.
	last map[string]string
}

// lastCap bounds convAnnouncer.last. Clearing it costs at most one repeated
// signal per item, which clients already tolerate (they pull the item).
const lastCap = 1024

func (a *convAnnouncer) enqueue(f func(context.Context)) {
	a.mu.Lock()
	a.queue = append(a.queue, f)
	start := !a.running
	a.running = true
	a.mu.Unlock()
	if start {
		go a.run()
	}
}

func (a *convAnnouncer) run() {
	ctx := context.Background()
	for {
		a.mu.Lock()
		if len(a.queue) == 0 {
			a.running = false
			a.mu.Unlock()
			return
		}
		f := a.queue[0]
		a.queue = a.queue[1:]
		a.mu.Unlock()
		f(ctx)
	}
}

// wireConversationEvents plugs the announcer into the records' owners.
func (h *Hub) wireConversationEvents() {
	if h.inbox == nil || h.reg == nil || h.convEvents != nil {
		return
	}
	a := &convAnnouncer{h: h}
	h.convEvents = a
	h.reg.ObserveEvents(func(e peer.Event) {
		if e.Type != "inbox_item" && e.Type != "inbox_updated" {
			return
		}
		id, _ := e.Payload["item_id"].(string)
		op := "updated"
		if e.Type == "inbox_item" {
			op = "added"
		}
		if id != "" {
			a.enqueue(func(ctx context.Context) { h.announceItem(ctx, id, op) })
		}
	})
	h.inbox.OnOutbound(func(id string) {
		a.enqueue(func(ctx context.Context) { h.announceItem(ctx, id, "added") })
	})
	h.observeMessages()
}

// observeMessages hooks the messages service into the announcer, once.
func (h *Hub) observeMessages() {
	a := h.convEvents
	if a == nil || h.messages == nil || a.hooked == h.messages {
		return
	}
	a.hooked = h.messages
	h.messages.OnRecord(func(m state.PeerMessage) {
		a.enqueue(func(ctx context.Context) { h.announceMessage(ctx, m) })
	})
	// The human's mail is read once its agent has it: the read receipt.
	h.messages.OnRead(func(m state.PeerMessage) {
		if m.TraceID == "" {
			return
		}
		a.enqueue(func(ctx context.Context) {
			if h.lookup().IsHuman(m.FromPeerID) {
				h.inbox.MarkSentRead(ctx, m.TraceID)
			}
			// The human's mail from another machine is named as the human
			// here too; its receipt belongs to home (#1137).
			h.noteRead(ctx, m)
		})
	})
}

// announceItem emits conversation_item for one of the human's items, placed
// as GET /conversation places it.
func (h *Hub) announceItem(ctx context.Context, id, op string) {
	ix, err := h.convIndex(ctx)
	if err != nil {
		return
	}
	var row *state.InboxIndexRow
	for i := range ix.rows {
		if ix.rows[i].ID == id {
			row = &ix.rows[i]
			break
		}
	}
	if row == nil {
		return
	}
	items, _, err := h.loadDirect(ctx, []state.InboxIndexRow{*row}, ix, h.lookup())
	if err != nil || len(items) != 1 {
		return
	}
	it := items[0]
	payload := map[string]any{"item_id": it.ID, "peer": it.Peer, "peer_id": it.Peer, "peer_name": it.PeerName, "kind": it.Kind, "state": it.State, "op": op, "from_role": it.From.Role}
	if it.ThreadID != "" {
		payload["thread_id"] = it.ThreadID
	}
	if it.Surface != "" {
		payload["surface"] = it.Surface
	}
	if it.DeliveryState != "" {
		payload["delivery"] = it.DeliveryState
	}
	// A delivery caveat recorded or settled is a change too (#1435 review).
	sig := it.Peer + "|" + it.Kind + "|" + it.State + "|" + it.ThreadID + "|" + fmt.Sprint(it.Unread) + "|" + it.DeliveryState + "|" + it.DeliveryWarning
	if a := h.convEvents; a != nil {
		if a.last == nil || len(a.last) >= lastCap {
			a.last = map[string]string{}
		}
		if a.last[it.ID] == sig && op == "updated" {
			return
		}
		a.last[it.ID] = sig
	}
	h.reg.Publish("conversation_item", payload)
}

// announceMessage emits activity_item for a peer-to-peer message. The
// human's own messages and messages to the human are their inbox items, and
// are announced as conversation_item instead.
func (h *Hub) announceMessage(ctx context.Context, m state.PeerMessage) {
	look := h.lookup()
	if conversation.HumanCopy(&m, look) {
		return
	}
	// A send that failed discards its message after recording it.
	if still, err := h.store.PeerMessage(ctx, m.ID); err != nil || still == nil {
		return
	}
	it := conversation.MessageItem(&m, look)
	payload := map[string]any{"item_id": it.ID, "item_type": it.Type, "peer": it.Peer, "peer_id": it.Peer, "peer_name": it.PeerName}
	if thread := firstNonEmptyString(m.CorrelationID, m.InReplyTo); thread != "" {
		payload["thread_id"] = thread
	}
	h.reg.Publish("activity_item", payload)
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
