package service

import (
	"context"
	"errors"
	"log"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// ============================================================================
// Inbox — the human peer's durable inbox (#466).
//
// Senders address the human; they never learn which surface renders it.
// Store is the only request-path cost: one INSERT plus its trace row. Pushes to
// surfaces (the Telegram bridge today) run on tracked goroutines and report
// back through the ordinary delivery_ack channel, so a slow or unreachable
// phone degrades to a surface_failed trace and never blocks the sender,
// startup, or shutdown.
//
// Trace stages written here, all on the item's own trace (the notify's
// delivery_id, or the ask's correlation_id), never with message text:
// inbox_stored, surface_pushed, surface_failed, inbox_read, inbox_replied.
// ============================================================================

// Inbox item kinds.
const (
	InboxNotify    = "notify"
	InboxAsk       = "ask"
	InboxAnswer    = "answer"
	InboxBroadcast = "broadcast"
)

// inboxPushTimeout bounds how long a push waits for a surface's receipt. The
// Telegram bridge retries transient failures well inside it.
const inboxPushTimeout = 60 * time.Second

// inboxCatchUpLimit bounds how many missed items a reconnecting surface is
// sent; the rest stay readable through the inbox.
const inboxCatchUpLimit = 20

// InboxStore is the persistence seam; *state.Store satisfies it.
type InboxStore interface {
	InsertInboxItem(ctx context.Context, item *state.InboxItem) error
	InboxItem(ctx context.Context, id string) (*state.InboxItem, error)
	InboxSeq(ctx context.Context) (int64, error)
	ListInbox(ctx context.Context, filter state.InboxFilter) ([]state.InboxItem, error)
	RecordInboxPush(ctx context.Context, itemID string, push state.InboxPush) error
	InboxItemBySurfaceRef(ctx context.Context, surface, ref string) (*state.InboxItem, error)
	AllUnrepliedInboxAsks(ctx context.Context) ([]state.InboxItem, error)
	UnresolvedOutboundAsks(ctx context.Context, cid string) ([]state.InboxItem, error)
	HasInboxAnswer(ctx context.Context, cid string) (bool, error)
	HasBareAckForOutbound(ctx context.Context, cid, asker string) (bool, error)
	InboxThreadRef(ctx context.Context, cid, surface string) (string, error)
	InboxItemRef(ctx context.Context, id, surface string) (string, error)
	OutboundItemByTrace(ctx context.Context, traceID string) (*state.InboxItem, error)
	MarkInboxRead(ctx context.Context, id, surface string) (bool, error)
	MarkInboxReplied(ctx context.Context, id string, reply state.InboxReply) (bool, error)
	RecordTrace(ctx context.Context, traceID, kind, stage, status, deliveryID, peerID, fromPeerID string, detail map[string]any) error
	UnrepliedInboxAsks(ctx context.Context, cid string) ([]state.InboxItem, error)
	HeldInboxItems(ctx context.Context, surface string) ([]state.InboxItem, error)
	HeldInboxCount(ctx context.Context, surface string) (int, error)
	ClaimHeldInboxPush(ctx context.Context, itemID, surface string) (bool, error)
	ResetReleasingInboxPushes(ctx context.Context) (int64, error)
	ResolveInboxItem(ctx context.Context, id, resolution, by, reason string) (bool, error)
	InboxItemByTrace(ctx context.Context, traceID string) (*state.InboxItem, error)
	MarkOutboundRead(ctx context.Context, traceID string) (string, bool, error)
	OutboundAskToMail(ctx context.Context, cid string) (int, error)
	QueuedAskToNotify(ctx context.Context, cid string) (int, error)
	OnceDone(ctx context.Context, key string) (bool, error)
	MarkOnceDone(ctx context.Context, key string) error
	InboxRefs(ctx context.Context, id, surface string) ([]string, error)
	PeerMessage(ctx context.Context, id string) (*state.PeerMessage, error)
	PeerMessagesByTrace(ctx context.Context, traceIDs []string) ([]state.PeerMessage, error)
}

// inboxRegistry is the slice of *peer.Registry the inbox reads and annotates.
type inboxRegistry interface {
	GetAllPeers() []*proto.Peer
	AddEvent(ctx context.Context, typ string, payload map[string]any) string
	UpdateMetadataByName(ctx context.Context, identifier string, metadata map[string]any) (bool, error)
}

// LocalSurface is a surface the daemon renders itself, with no peer of its
// own: the dashboard, over its event stream. Push returns once the surface has
// the item or fails; its error is the push's receipt.
type LocalSurface interface {
	Name() string
	Live() bool
	Push(ctx context.Context, item *state.InboxItem) error
}

// InboxReceipt is what a sender learns synchronously: the item was stored and
// which surfaces a push was started on. Per-surface outcomes land in traces.
type InboxReceipt struct {
	ItemID   string
	Surfaces []string
	// Thread is the ask the item was filed under, "" when unthreaded.
	Thread string
}

// InboxStoreParams describes one inbound item.
type InboxStoreParams struct {
	Kind          string
	TraceID       string
	TraceKind     string
	FromPeerID    string
	FromName      string
	CorrelationID string
	// ProgressOn is an ask a notify reports progress on (#477). It becomes
	// the item's thread only when the ask is threadable and the sender asked
	// or holds it; the item stays a notify either way.
	ProgressOn  string
	Text        string
	Attachments []map[string]any
	Question    map[string]any
	InReplyTo   string
}

// Inbox owns the human peer's items and their surface pushes.
type Inbox struct {
	store     InboxStore
	reg       inboxRegistry
	transport Transport
	asks      *AskTracker
	cfg       config.HumanConfig
	// labels names a peer id as people read it (the hub's proto.Labels), so
	// a pushed item's sender reads the same on a bridge as in the app; nil
	// leaves pushes without labels.
	labels func(id string) string

	mu        sync.RWMutex
	human     proto.PeerID
	humanName proto.DisplayName
	local     []LocalSurface
	outbound  []func(itemID string) // OnOutbound; guarded by mu
	// outMu orders an outbound item's record (and its OnOutbound hooks)
	// before its read receipt: the receipt of a send the agent read while it
	// was being delivered can arrive while the item is being written, and
	// must not be heard before the item itself.
	outMu sync.Mutex

	pushTimeout  time.Duration
	catchUpLimit int
	// liveMu orders Store (insert, pick live surfaces, claim their pushes)
	// against CatchUp's snapshot of what is stored and in flight, so a live
	// push is never mistaken for a missed one.
	liveMu  sync.Mutex
	pushing map[pushKey]struct{} // pushes in flight
	baseCtx context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	closeMu sync.Mutex
	closed  bool

	// settles are AskSettled events waiting for the one drainer, which
	// publishes them in the order the tracker reported them.
	settleMu sync.Mutex
	settles  []AskSettled
	draining bool
	applied  map[string]appliedSettle // per ask, the newest Seq published

	// now is the clock quiet hours read (tests replace it). mayHold marks
	// the surfaces that may have held items, so a Store outside quiet hours
	// looks for a backlog only when one can exist; every surface starts
	// marked, since the store may hold items from before a restart.
	now func() time.Time
	// presenceMu serializes SyncPresence, so a slower call never writes an
	// older view (a stale held count) over a newer one.
	presenceMu sync.Mutex
	holdMu     sync.Mutex
	mayHold    map[string]bool
	cleared    map[string]bool // surfaces whose backlog was looked for and found empty
	// retry is, per surface, when the Store trigger may next retry a
	// release that failed, and the backoff that set it.
	retry map[string]releaseBackoff
	// releasing serializes releases per surface, so concurrent triggers
	// deliver its backlog oldest first rather than interleaved.
	releasing map[string]*sync.Mutex
}

// NewInbox wires the inbox. asks may be nil (no thread validation: items never
// carry a correlation_id then).
func NewInbox(store InboxStore, reg inboxRegistry, transport Transport, asks *AskTracker, cfg config.HumanConfig) *Inbox {
	ctx, cancel := context.WithCancel(context.Background())
	return &Inbox{store: store, reg: reg, transport: transport, asks: asks, cfg: cfg,
		pushTimeout: inboxPushTimeout, catchUpLimit: inboxCatchUpLimit, pushing: map[pushKey]struct{}{},
		baseCtx: ctx, cancel: cancel, now: time.Now, mayHold: map[string]bool{}, cleared: map[string]bool{}, retry: map[string]releaseBackoff{}, releasing: map[string]*sync.Mutex{}}
}

// SetHuman records the registered human peer.
func (i *Inbox) SetHuman(id proto.PeerID, name proto.DisplayName) {
	i.mu.Lock()
	i.human, i.humanName = id, name
	i.mu.Unlock()
}

// AddSurface adds a surface the daemon renders itself.
func (i *Inbox) AddSurface(s LocalSurface) {
	i.mu.Lock()
	i.local = append(i.local, s)
	i.mu.Unlock()
}

func (i *Inbox) localSurfaces() []LocalSurface {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return append([]LocalSurface(nil), i.local...)
}

// OwnerOf is who acts for name: the human for one of its local surfaces
// (the dashboard, which is not a registered peer), else name itself. A
// scheduler tells the owner when a schedule made there fails.
func (i *Inbox) OwnerOf(name string) string {
	if i == nil {
		return name
	}
	for _, s := range i.localSurfaces() {
		if s.Name() == name {
			if _, humanName := i.Human(); humanName != "" {
				return string(humanName)
			}
		}
	}
	return name
}

// Human returns the human peer's id and name ("" before registration).
func (i *Inbox) Human() (proto.PeerID, proto.DisplayName) {
	if i == nil {
		return "", ""
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.human, i.humanName
}

// humanItemRef is what an agent's in_reply_to names, in the human's terms:
// the agent's copy of a message the human sent (msg-...) is the human's own
// sent item (inb-...), so web, iOS and the chat surfaces thread the reply
// under it. Anything else is kept as given.
func (i *Inbox) humanItemRef(ctx context.Context, ref string) string {
	if !strings.HasPrefix(ref, "msg-") {
		return ref
	}
	human, _ := i.Human()
	msg, err := i.store.PeerMessage(ctx, ref)
	if err != nil || msg == nil || human == "" || msg.FromPeerID != string(human) || msg.TraceID == "" {
		return ref
	}
	if sent, err := i.store.OutboundItemByTrace(ctx, msg.TraceID); err == nil && sent != nil {
		return sent.ID
	}
	return ref
}

// Owns reports whether p is the human peer whose messages the inbox stores.
func (i *Inbox) Owns(p *proto.Peer) bool {
	id, _ := i.Human()
	return p != nil && id != "" && p.PeerID == id
}

// Store persists one inbound item, records inbox_stored, and starts the
// surface pushes in the background.
func (i *Inbox) Store(ctx context.Context, params InboxStoreParams) (InboxReceipt, error) {
	human, humanName := i.Human()
	if human == "" {
		return InboxReceipt{}, errors.New("inbox: human peer not registered")
	}
	item := &state.InboxItem{
		ID:            state.NewInboxItemID(),
		Direction:     state.InboxIn,
		Kind:          params.Kind,
		TraceID:       params.TraceID,
		TraceKind:     params.TraceKind,
		FromPeerID:    params.FromPeerID,
		FromName:      params.FromName,
		ToPeerID:      string(human),
		ToName:        string(humanName),
		CorrelationID: firstNonEmpty(i.threadable(params.CorrelationID), i.progressThread(params.ProgressOn, params.FromPeerID)),
		Text:          params.Text,
		Attachments:   params.Attachments,
		Question:      params.Question,
		InReplyTo:     i.humanItemRef(ctx, params.InReplyTo),
	}
	if item.TraceID == "" {
		item.TraceID = item.ID
	}
	if item.TraceKind == "" {
		item.TraceKind = params.Kind
	}
	if item.Kind == InboxAnswer && item.CorrelationID == "" {
		// A reply to a thread the daemon no longer knows is still worth
		// showing, just not threaded.
		item.Kind = InboxNotify
	}
	i.liveMu.Lock()
	if err := i.store.InsertInboxItem(ctx, item); err != nil {
		i.liveMu.Unlock()
		return InboxReceipt{}, err
	}
	var targets []surfaceTarget
	for _, target := range i.toOrigin(ctx, item, i.pushTargets(item.Kind)) {
		if i.claim(item.ID, target.name) {
			targets = append(targets, target)
		}
	}
	i.liveMu.Unlock()
	names := make([]string, 0, len(targets))
	for _, target := range targets {
		names = append(names, target.name)
	}
	i.trace(ctx, item, "inbox_stored", "", map[string]any{"item_id": item.ID, "kind": item.Kind, "surfaces": names})
	i.reg.AddEvent(ctx, "inbox_item", map[string]any{
		"item_id": item.ID, "kind": item.Kind, "from": item.FromName,
		"from_peer_id": item.FromPeerID, "correlation_id": item.CorrelationID,
	})

	snapshot := *item
	now := i.now()
	for _, target := range targets {
		target := target
		hold := i.holds(&snapshot, target, now)
		if !i.spawn(func() {
			if hold {
				i.hold(&snapshot, target, now)
				return
			}
			// Outside its quiet hours, a surface's backlog lands before
			// the new item (the first of the lazy release triggers).
			i.releaseIfDue(target, now)
			i.push(&snapshot, target)
		}) {
			i.release(item.ID, target.name)
		}
	}
	return InboxReceipt{ItemID: item.ID, Surfaces: names, Thread: item.CorrelationID}, nil
}

// RecordOutbound stores what the human sent (an ask typed on a surface) so the
// recipient's reply can thread against it. ref is the surface's own message
// id, when the surface has one.
func (i *Inbox) RecordOutbound(ctx context.Context, cid string, to *proto.Peer, text, surface, ref, inReplyTo string) {
	human, humanName := i.Human()
	if human == "" || to == nil {
		return
	}
	item := &state.InboxItem{
		Direction: state.InboxOut, Kind: InboxAsk, TraceID: cid, TraceKind: "ask",
		FromPeerID: string(human), FromName: string(humanName),
		ToPeerID: string(to.PeerID), ToName: string(to.DisplayName),
		CorrelationID: cid, Text: text, InReplyTo: inReplyTo,
	}
	i.recordOutboundItem(ctx, item, surface, ref)
}

// recordOutboundItem stores one of the human's sends, with the surface it was
// written on, then tells the OnOutbound hooks; under outMu, so a read
// receipt for it (MarkSentRead) is heard after it.
func (i *Inbox) recordOutboundItem(ctx context.Context, item *state.InboxItem, surface, ref string) {
	i.outMu.Lock()
	defer i.outMu.Unlock()
	if err := i.store.InsertInboxItem(ctx, item); err != nil {
		log.Printf("inbox: record outbound %s %s: %v", item.TraceKind, item.TraceID, err)
		return
	}
	if surface != "" {
		if err := i.store.RecordInboxPush(ctx, item.ID, state.InboxPush{Surface: surface, Status: state.PushPushed, SurfaceRef: ref}); err != nil {
			log.Printf("inbox: record outbound %s surface %s: %v", item.TraceKind, item.TraceID, err)
		}
	}
	i.recordedOutbound(item.ID)
}

// RecordRendered records that surface showed item as ref (a surface's own
// message id), and as each of more (its other messages: the rest of a split
// text, a note under it), so BySurfaceRef finds the item from a reply to any
// of them. ref stays the one later edits and thread replies anchor to.
func (i *Inbox) RecordRendered(ctx context.Context, itemID, surface, ref string, more ...string) error {
	return i.store.RecordInboxPush(ctx, itemID, state.InboxPush{Surface: surface, Status: state.PushPushed, SurfaceRef: ref, Refs: more})
}

// Get returns one item ((nil, nil) when unknown).
func (i *Inbox) Get(ctx context.Context, id string) (*state.InboxItem, error) {
	return i.store.InboxItem(ctx, id)
}

// List returns inbound items, newest first.
func (i *Inbox) List(ctx context.Context, filter state.InboxFilter) ([]state.InboxItem, error) {
	return i.store.ListInbox(ctx, filter)
}

// BySurfaceRef finds the item a reply to ref on surface acts on: the item
// rendered as ref, unless that item cannot be answered and its thread holds
// an ask the human can still answer. Then the reply answers that ask. A
// progress notify filed under an open ask (#477) is such an item, and on
// Slack, where a thread reply names only the thread, a reply in the thread
// reaches the newest item there. Without this, an answer typed under "CI is
// running" would open a new ask and leave the real question open.
func (i *Inbox) BySurfaceRef(ctx context.Context, surface, ref string) (*state.InboxItem, error) {
	item, err := i.store.InboxItemBySurfaceRef(ctx, surface, ref)
	if err != nil || item == nil || item.CorrelationID == "" || i.Answerable(item) {
		return item, err
	}
	open, err := i.store.UnrepliedInboxAsks(ctx, item.CorrelationID)
	if err != nil {
		return nil, err
	}
	for index := range open {
		if i.Answerable(&open[index]) {
			return &open[index], nil
		}
	}
	return item, nil
}

// RenderedAs finds the item a surface rendered as ref, exactly: unlike
// BySurfaceRef it never follows a thread to another item.
func (i *Inbox) RenderedAs(ctx context.Context, surface, ref string) (*state.InboxItem, error) {
	return i.store.InboxItemBySurfaceRef(ctx, surface, ref)
}

// TextAnswerable reports whether text alone can answer item: an ask the
// human can answer now whose question, if any, is not a choice (a choice
// needs one of its options).
func (i *Inbox) TextAnswerable(item *state.InboxItem) bool {
	if !i.Answerable(item) {
		return false
	}
	ask, ok := i.asks.Get(item.CorrelationID)
	if !ok {
		return false
	}
	kind, _ := ask.Question["kind"].(string)
	return kind != "choice"
}

// OpenAsks is every ask that waits on the human: an unreplied ask item the
// human can answer now, newest first, read or not. It is the one definition
// of "needs a reply" that every list of open asks reads.
func (i *Inbox) OpenAsks(ctx context.Context) ([]state.InboxItem, error) {
	items, err := i.store.AllUnrepliedInboxAsks(ctx)
	if err != nil {
		return nil, err
	}
	open := items[:0]
	for index := range items {
		if i.Answerable(&items[index]) {
			open = append(open, items[index])
		}
	}
	return open, nil
}

// Resolutions of an inbox item closed by someone other than the human (#732).
const (
	ResolutionWithdrawn = "withdrawn" // an ask its sender, the operator or an orchestrator cancelled
	ResolutionResolved  = "resolved"  // a notice its sender closed
	// An ask that closed without the human (#733).
	ResolutionExpired = "expired" // its lifetime ran out
	ResolutionClosed  = "closed"  // closed some other way (send failure, its holder retired, ...)
	ResolutionLost    = "lost"    // the daemon no longer holds it (closed while down, or before #718)
	ResolutionFailed  = "failed"  // the human's mail, recorded before it went out, that was refused (#1150)
)

// Outcomes of the human's own sends (#762 item 5), recorded in the same
// fields; withdrawn, expired, closed and lost read as they do for an ask the
// human was sent.
const (
	OutcomeAnswered = "answered" // the agent acked, with or without words, or answered
	OutcomeDeclined = "declined" // the agent declined it
)

// CloseMail closes the human's own ask that became mail (the mail model's
// one-time step at upgrade): nothing was waiting on it any more.
const CloseMail = "mail"

// CloseUndelivered closes an ask whose queued copy was replayed to its holder
// state.MaxReplayAttempts times and never taken (#1009): it reads lost.
const CloseUndelivered = "undelivered"

// SendOutcome is how the human's own send reads once its ask closed with
// reason, and why. A cancel reads withdrawn (the human took it back); a
// cancel by anyone else carries attribution on its accepted settle event.
func SendOutcome(ask *Ask, reason string) (outcome, why string) {
	switch reason {
	case "ack", "ack_with_msg":
		return OutcomeAnswered, ""
	case "answered":
		if answeredByDefault(ask) {
			return ResolutionExpired, "no answer before it timed out"
		}
		return OutcomeAnswered, ""
	case "declined":
		why := ""
		if ask.ReplyText != nil {
			why = strings.TrimSpace(*ask.ReplyText)
		}
		return OutcomeDeclined, why
	case "cancelled":
		return ResolutionWithdrawn, ""
	case "evicted", "expired":
		return ResolutionExpired, "no answer before it expired, or its holder left the mesh"
	case "reply_to":
		return ResolutionClosed, "superseded by a follow-up"
	case "send_failed", "not_delivered":
		return ResolutionClosed, "could not be delivered"
	case CloseUndelivered:
		return ResolutionLost, "its agent never took it"
	}
	return ResolutionClosed, reason
}

// recordSendClosed records the outcome on the human's own item once the ask
// it sent closed, so every surface can show it (#762 item 5). The settle
// drainer calls it for every close, in the tracker's order, so evictions and
// failed sends are recorded too. The first outcome recorded stays. Live
// clients hear it as inbox_updated. A send that expired unanswered, or was
// lost (never taken, #1009), is also announced to the surface the human
// wrote it on, under their message: otherwise a chat surface, which shows
// no send state, would stay silent (#762 item 22, #1090). An answer needs no notice (it arrives itself), nor does
// the human's own withdrawal, nor a send that failed at once (send_failed):
// the route already told the surface it was not sent.
func (i *Inbox) recordSendClosed(ctx context.Context, ask *Ask, reason string, cancellation CancelAttribution) {
	if reason == "cancelled" && cancellation.By != "" {
		why := "cancelled by " + cancellation.ByName
		if cancellation.Reason != "" {
			why += ": " + cancellation.Reason
		}
		i.resolveSend(ctx, ask.CorrelationID, ResolutionClosed, cancellation.By, cancellation.ByName, why, false)
		return
	}
	outcome, why := SendOutcome(ask, reason)
	announce := outcome == ResolutionExpired || outcome == ResolutionLost
	by, byName := daemonResolver, ""
	switch outcome {
	case OutcomeAnswered, OutcomeDeclined:
		by, byName = string(ask.ToPeerID), "@"+string(ask.ToPeerName)
	case ResolutionWithdrawn:
		by = string(ask.FromPeerID)
	}
	i.resolveSend(ctx, ask.CorrelationID, outcome, by, byName, why, announce)
}

func (i *Inbox) resolveSend(ctx context.Context, cid, outcome, by, byName, why string, announce bool) {
	items, err := i.store.UnresolvedOutboundAsks(ctx, cid)
	if err != nil {
		log.Printf("inbox: outcome of %s: %v", cid, err)
		return
	}
	for idx := range items {
		if _, err := i.resolve(ctx, &items[idx], outcome, by, byName, why, announce); err != nil {
			log.Printf("inbox: outcome of %s: %v", cid, err)
		}
	}
}

// daemonResolver is who closed an item when no one did: the daemon.
const daemonResolver = "daemon"

// Resolve records that item was closed by someone other than the human (#732)
// and tells every surface at once: the item leaves needs-reply and unread
// everywhere and stays in history. by is who did it (a peer id or
// "operator"), byName how surfaces name them. False when the item was already
// resolved or answered.
func (i *Inbox) Resolve(ctx context.Context, item *state.InboxItem, resolution, by, byName, reason string) (bool, error) {
	return i.resolve(ctx, item, resolution, by, byName, reason, true)
}

// RecordSendFailed resolves the human's own mail, recorded before it went
// out (#1150), as not delivered, with reason: the error its route returned.
// The route told the surface already, so nothing is announced.
func (i *Inbox) RecordSendFailed(ctx context.Context, traceID, reason string) {
	item, err := i.store.OutboundItemByTrace(ctx, traceID)
	if err != nil || item == nil {
		log.Printf("inbox: record failed send %s: no item (%v)", traceID, err)
		return
	}
	human, humanName := i.Human()
	if _, err := i.resolve(ctx, item, ResolutionFailed, string(human), string(humanName), reason, false); err != nil {
		log.Printf("inbox: record failed send %s: %v", traceID, err)
	}
}

// resolve is Resolve; announce false records it without telling surfaces
// (a startup sweep over old items must not post under each of them).
func (i *Inbox) resolve(ctx context.Context, item *state.InboxItem, resolution, by, byName, reason string, announce bool) (bool, error) {
	changed, err := i.store.ResolveInboxItem(ctx, item.ID, resolution, by, reason)
	if err != nil || !changed {
		return changed, err
	}
	detail := map[string]any{"item_id": item.ID, "resolution": resolution, "resolved_by": by, "read": true, "answerable": false}
	i.trace(ctx, item, "inbox_resolved", "", detail)
	i.reg.AddEvent(ctx, "inbox_updated", detail)
	if announce {
		id, sentTo := item.ID, ""
		if item.Direction == state.InboxOut {
			sentTo = item.ToName
		}
		i.spawn(func() { i.announceResolved(id, resolution, byName, reason, sentTo) })
	}
	return true, nil
}

// closeResolution is how the human's item reads once the ask behind it
// closed without them, and why, in words; "" when the close is recorded
// elsewhere: the human's own answer (as the reply) or a cancel (WithdrawAsk,
// with its actor). held reports whether the human still held the ask.
func closeResolution(ask *Ask, reason string, held bool) (resolution, why string) {
	if !held {
		// They handed it on, and it closed with its new holder.
		switch reason {
		case "cancelled":
			return "", ""
		case "evicted", "expired":
			return ResolutionExpired, "handed on, and it expired with its new holder"
		}
		return ResolutionClosed, "handed on, and settled by its new holder"
	}
	switch reason {
	case "ack", "ack_with_msg", "declined", "cancelled":
		return "", ""
	case "answered":
		// A blocking question's timer commits its default answer: the human
		// did not answer, it timed out.
		if answeredByDefault(ask) {
			return ResolutionExpired, "no answer before it timed out"
		}
		return "", ""
	case "evicted", "expired":
		return ResolutionExpired, "no answer before it expired, or its asker left the mesh"
	case "reply_to":
		return ResolutionClosed, "superseded by a follow-up"
	case "send_failed", "not_delivered":
		return ResolutionClosed, "could not be delivered"
	case CloseUndelivered:
		return ResolutionLost, "its agent never took it"
	}
	return ResolutionClosed, reason
}

// ccAnswer is the answer a human who forwarded ask should see: its reply
// text (or chosen option) when it closed answered by someone the human
// delegated it to. "" when the human did not forward it or it closed
// without an answer.
func ccAnswer(ask *Ask, reason string, human proto.PeerID) string {
	if ask == nil || !ask.Closed || ask.ToPeerID == human {
		return ""
	}
	forwarded := false
	for _, d := range ask.Delegations {
		// The human handed it on themselves (a reassign by the operator or
		// an orchestrator sets By and is no forward).
		if d.FromPeerID == human && d.By == "" {
			forwarded = true
			break
		}
	}
	if !forwarded {
		return ""
	}
	switch reason {
	case "ack_with_msg":
		if ask.ReplyText != nil {
			return strings.TrimSpace(*ask.ReplyText)
		}
	case "answered":
		if ask.Answer == nil || answeredByDefault(ask) {
			return "" // a timer's default is nobody's answer
		}
		for _, v := range []*string{ask.Answer.Text, ask.Answer.Message, ask.Answer.OptionID} {
			if v != nil && strings.TrimSpace(*v) != "" {
				return strings.TrimSpace(*v)
			}
		}
	}
	return ""
}

// ccForwarded records the answer to an ask the human forwarded as a note to
// them, linked under the item they forwarded: a note, never an ask, so it
// does not need them. (The ask has closed, so it is not threaded by
// correlation id; in_reply_to places it.)
func (i *Inbox) ccForwarded(ctx context.Context, ask *Ask, forwarded *state.InboxItem, text string) {
	if _, err := i.Store(ctx, InboxStoreParams{
		Kind:          InboxNotify,
		TraceID:       ask.CorrelationID,
		TraceKind:     "ask",
		FromPeerID:    string(ask.ToPeerID),
		FromName:      string(ask.ToPeerName),
		CorrelationID: ask.CorrelationID,
		Text:          text,
		Attachments:   ask.ReplyAttachments,
		InReplyTo:     forwarded.ID,
	}); err != nil {
		log.Printf("inbox: cc the answer to forwarded %s: %v", ask.CorrelationID, err)
	}
}

// SweepLost marks lost every unanswered ask item whose ask the tracker no
// longer holds: it closed while the daemon was down, or before open asks
// survived a restart (#718). Run once at startup, after asks are restored
// and rehydrated. Surfaces are not told: these are old items.
func (i *Inbox) SweepLost(ctx context.Context) (int, error) {
	// First, the human's open sends become mail: they are no longer asks,
	// so the sweep below must not read them as lost.
	if n, err := i.HumanSendsToMail(ctx); err != nil {
		return 0, err
	} else if n > 0 {
		log.Printf("inbox: %d open sends of the human's became mail", n)
	}
	items, err := i.store.AllUnrepliedInboxAsks(ctx)
	if err != nil {
		return 0, err
	}
	lost := 0
	for idx := range items {
		item := &items[idx]
		if item.Resolution != "" || item.CorrelationID == "" {
			continue
		}
		if i.asks != nil {
			if _, ok := i.asks.Get(item.CorrelationID); ok {
				continue
			}
		}
		changed, err := i.resolve(ctx, item, ResolutionLost, daemonResolver, "", "no longer open when the daemon started", false)
		if err != nil {
			return lost, err
		}
		if changed {
			lost++
		}
	}
	// The human's own sends that closed with no outcome recorded (before
	// #762 item 5, or while the daemon was down): answered when the agent's
	// answer reached the inbox or an accepted bare ack remains in the ledger,
	// else lost. Quiet, like the asks above. Existing outcomes are not rewritten.
	sends, err := i.store.UnresolvedOutboundAsks(ctx, "")
	if err != nil {
		return lost, err
	}
	for idx := range sends {
		item := &sends[idx]
		if i.asks != nil {
			if ask, ok := i.asks.Get(item.CorrelationID); ok && !ask.Closed {
				continue // still waiting for its agent
			}
		}
		outcome, why := ResolutionLost, "no longer open when the daemon started"
		if answered, err := i.store.HasInboxAnswer(ctx, item.CorrelationID); err != nil {
			return lost, err
		} else if answered {
			outcome, why = OutcomeAnswered, ""
		} else if acked, err := i.store.HasBareAckForOutbound(ctx, item.CorrelationID, item.FromPeerID); err != nil {
			return lost, err
		} else if acked {
			outcome, why = OutcomeAnswered, ""
		}
		if _, err := i.resolve(ctx, item, outcome, daemonResolver, "", why, false); err != nil {
			return lost, err
		}
	}
	return lost, nil
}

// HumanSendsToMail is the mail model's one-time step at upgrade, run by
// SweepLost at startup: the human's own asks to agents on this machine that
// are still open become mail. Each is closed (CloseMail) so no agent is
// reminded of it, its item in the human's conversation reads as mail, and a
// copy still queued for an agent that is away is kept as a plain message. An
// agent that acks one with a message still reaches the human on its thread
// (the hub's ack). The agents' questions to the human and asks to agents on
// other machines are left as they are. Later starts find none: the human's
// sends no longer open asks. It runs once per store (daemon_meta): an ask
// the human opens later (POST /ask) stays an ask across restarts.
func (i *Inbox) HumanSendsToMail(ctx context.Context) (int, error) {
	human, _ := i.Human()
	if human == "" || i.asks == nil {
		return 0, nil
	}
	if done, err := i.store.OnceDone(ctx, humanSendsToMailStep); err != nil || done {
		return 0, err
	}
	n := 0
	for _, ask := range i.asks.OpenAsks() {
		if ask.FromPeerID != human || ask.ToPeerID == human || proto.IsRemotePeerID(ask.ToPeerID) {
			continue
		}
		cid := ask.CorrelationID
		if _, err := i.store.QueuedAskToNotify(ctx, cid); err != nil {
			return n, err
		}
		if _, err := i.store.OutboundAskToMail(ctx, cid); err != nil {
			return n, err
		}
		if _, ok := i.asks.Close(ctx, cid, CloseMail); ok {
			n++
		} else {
			log.Printf("inbox: %s became mail but its ask did not close", cid)
		}
	}
	return n, i.store.MarkOnceDone(ctx, humanSendsToMailStep)
}

// humanSendsToMailStep names HumanSendsToMail's run in daemon_meta.
const humanSendsToMailStep = "human_sends_to_mail"

// WithdrawAsk resolves the human's unanswered items for ask cid as withdrawn
// (the ask was cancelled, so nothing is left to answer) and reports how many
// it changed.
func (i *Inbox) WithdrawAsk(ctx context.Context, cid, by, byName, reason string) (int, error) {
	items, err := i.store.UnrepliedInboxAsks(ctx, cid)
	if err != nil {
		return 0, err
	}
	changed := 0
	for idx := range items {
		ok, err := i.Resolve(ctx, &items[idx], ResolutionWithdrawn, by, byName, reason)
		if err != nil {
			return changed, err
		}
		if ok {
			changed++
		}
	}
	return changed, nil
}

// AskItems is the human's unanswered items for ask cid.
func (i *Inbox) AskItems(ctx context.Context, cid string) ([]state.InboxItem, error) {
	return i.store.UnrepliedInboxAsks(ctx, cid)
}

// OnOutbound calls f with the id of each item the human sends (their asks
// and notifies), which emit no inbox event of their own. Set while wiring;
// f must hand the id to its own worker.
func (i *Inbox) OnOutbound(f func(itemID string)) {
	i.mu.Lock()
	i.outbound = append(i.outbound, f)
	i.mu.Unlock()
}

func (i *Inbox) recordedOutbound(itemID string) {
	i.mu.RLock()
	fs := append([]func(string){}, i.outbound...)
	i.mu.RUnlock()
	for _, f := range fs {
		f(itemID)
	}
}

// RecordOutboundNotify records a notify the human sent (#740), so their side
// of a conversation holds their notifies as well as their asks. ref is the
// surface's own message id, when it has one.
func (i *Inbox) RecordOutboundNotify(ctx context.Context, deliveryID string, to *proto.Peer, text, surface, ref, inReplyTo string) {
	human, humanName := i.Human()
	if human == "" || to == nil {
		return
	}
	item := &state.InboxItem{
		Direction: state.InboxOut, Kind: InboxNotify, TraceID: deliveryID, TraceKind: "notify",
		FromPeerID: string(human), FromName: string(humanName),
		ToPeerID: string(to.PeerID), ToName: string(to.DisplayName),
		Text: text, InReplyTo: inReplyTo,
	}
	i.recordOutboundItem(ctx, item, surface, ref)
}

// MarkSentRead records the read receipt of the human's own message sent as
// delivery traceID: its agent read it (the delivery reached the agent's
// context, or the agent fetched it). Live clients hear it as inbox_updated.
func (i *Inbox) MarkSentRead(ctx context.Context, traceID string) {
	if traceID == "" {
		return
	}
	i.outMu.Lock()
	defer i.outMu.Unlock()
	id, changed, err := i.store.MarkOutboundRead(ctx, traceID)
	if err != nil {
		log.Printf("inbox: read receipt for %s: %v", traceID, err)
		return
	}
	if changed {
		// The receipt is proof of delivery on the send's own trace too, so
		// a doubt about it (delivery_uncertain) reads as settled there as
		// it does on the item (#1442).
		if item, err := i.store.InboxItem(ctx, id); err == nil && item != nil {
			i.trace(ctx, item, StageRecipientRead, "ok", map[string]any{"item_id": item.ID})
		}
		i.reg.AddEvent(ctx, "inbox_updated", map[string]any{"item_id": id, "read_by_recipient": true})
	}
}

// StageRecipientRead records on the human's send that its recipient read
// it: a delivery the Wire counts.
const StageRecipientRead = "recipient_read"

// MarkSentUncertain records on the human's sent item itemID that its
// delivery may have landed unconfirmed and is not sent again (#1435): a
// delivery_uncertain stage on the item's own trace, with warning as the
// text a surface shows. Every rendering of the item reads it from there,
// so it survives a reload; surfaces hear an inbox_updated for it.
func (i *Inbox) MarkSentUncertain(ctx context.Context, itemID, warning string) {
	if itemID == "" || warning == "" {
		return
	}
	item, err := i.store.InboxItem(ctx, itemID)
	if err != nil || item == nil {
		log.Printf("inbox: mark %s uncertain: %v", itemID, err)
		return
	}
	detail := map[string]any{"item_id": item.ID, "warning": warning}
	if item.Direction == state.InboxOut {
		// The human's own send: to_peer names its recipient, since the
		// stage's peer is the human (#1442). A held ask passed on keeps its
		// trace's own hops.
		detail["to_peer"] = item.ToPeerID
	}
	i.trace(ctx, item, state.StageDeliveryUncertain, "uncertain", detail)
	i.reg.AddEvent(ctx, "inbox_updated", map[string]any{"item_id": item.ID, "delivery": state.DeliveryUncertain})
}

// MarkSentLost records that the human's own mail sent as delivery traceID
// was given up undelivered (#1009): it reads lost, with why. Live clients
// hear it as inbox_updated, and the surface it was written on is told
// under the human's message (#1090).
func (i *Inbox) MarkSentLost(ctx context.Context, traceID, why string) {
	i.outMu.Lock()
	defer i.outMu.Unlock()
	item, err := i.store.OutboundItemByTrace(ctx, traceID)
	if err != nil || item == nil {
		if err != nil {
			log.Printf("inbox: lost %s: %v", traceID, err)
		}
		return
	}
	if _, err := i.resolve(ctx, item, ResolutionLost, daemonResolver, "", why, true); err != nil {
		log.Printf("inbox: lost %s: %v", traceID, err)
	}
}

// ItemByDelivery finds the item a notify to the human was stored as, by its
// delivery id. (nil, nil) when there is none.
func (i *Inbox) ItemByDelivery(ctx context.Context, deliveryID string) (*state.InboxItem, error) {
	return i.store.InboxItemByTrace(ctx, deliveryID)
}

// announceResolved tells each live inbox surface that rendered the item which
// of its messages to mark. Best effort: the item's state is already stored
// and every client reads it from there.
func (i *Inbox) announceResolved(itemID, resolution, byName, reason, sentTo string) {
	ctx, cancel := context.WithTimeout(i.baseCtx, i.pushTimeout+5*time.Second)
	defer cancel()
	for _, t := range i.pushTargets("") {
		if t.peer == nil || !proto.HasCapability(t.peer.Metadata, proto.CapInboxSurface) {
			continue
		}
		refs, err := i.store.InboxRefs(ctx, itemID, t.name)
		if err != nil || len(refs) == 0 {
			continue
		}
		frame := map[string]any{
			"type": string(proto.FrameInboxResolved), "item_id": itemID, "resolution": resolution,
			"by": byName, "reason": reason, "refs": refs,
		}
		if sentTo != "" {
			frame["sent_to"] = sentTo // the human's own send, to this agent
		}
		if err := i.transport.Send(ctx, t.peer.PeerID, frame); err != nil {
			log.Printf("inbox: tell %s that %s was %s: %v", t.name, itemID, resolution, err)
		}
	}
}

// MarkRead marks the item read for every surface; repeat calls are no-ops.
func (i *Inbox) MarkRead(ctx context.Context, item *state.InboxItem, surface string) error {
	changed, err := i.store.MarkInboxRead(ctx, item.ID, surface)
	if err != nil || !changed {
		return err
	}
	i.trace(ctx, item, "inbox_read", "", map[string]any{"item_id": item.ID, "surface": surface})
	i.reg.AddEvent(ctx, "inbox_updated", map[string]any{"item_id": item.ID, "read": true, "surface": surface})
	return nil
}

// Answerable reports whether the human can still answer an item: an ask the
// tracker holds open with the human as its holder. Anything else (a closed,
// expired or moved ask, or not an ask) takes a reply as a new message.
func (i *Inbox) Answerable(item *state.InboxItem) bool {
	if item == nil || item.Direction != state.InboxIn || item.Kind != InboxAsk || item.CorrelationID == "" || i.asks == nil {
		return false
	}
	human, _ := i.Human()
	ask, ok := i.asks.Get(item.CorrelationID)
	return ok && !ask.Closed && ask.ToPeerID == human
}

// AskSettled is the inbox's plug on the tracker's settle socket: when an ask
// the human holds closes, moves away from the human, or comes back, the
// human's unreplied items for it change answerability. Each is traced and
// published (inbox_updated), so a surface stops offering an answer that the
// daemon would refuse. One drainer on the inbox's own goroutine publishes the
// events in the order the tracker reported them, each with the state that
// event left, so the last update for an item tells the truth.
func (i *Inbox) AskSettled(ev AskSettled) {
	human, _ := i.Human()
	if human == "" || ev.Ask == nil {
		return
	}
	held := ev.Ask.ToPeerID == human || ev.MovedFrom == human || (ev.Ask.Closed && ev.Ask.HeldBefore(human))
	// The human's own send closing, however it closed (#762 item 5).
	sent := ev.Ask.Closed && ev.Ask.FromPeerID == human
	if !held && !sent {
		return
	}
	i.settleMu.Lock()
	i.settles = append(i.settles, ev)
	start := !i.draining
	i.draining = true
	i.settleMu.Unlock()
	if start && !i.spawn(i.drainSettles) {
		i.settleMu.Lock()
		i.settles, i.draining = nil, false // closed: nothing publishes any more
		i.settleMu.Unlock()
	}
}

// appliedSettle is the newest event published for an ask. A closed ask's
// entry stays briefly as a tombstone, so an older move or return that reaches
// the inbox after the close cannot publish the ask as answerable again.
type appliedSettle struct {
	seq      uint64
	closedAt time.Time
}

// settleTombstone is how long a closed ask's entry outlives the close: far
// longer than two unlocking goroutines can be apart.
const settleTombstone = time.Minute

func (i *Inbox) drainSettles() {
	human, _ := i.Human()
	for {
		i.settleMu.Lock()
		if len(i.settles) == 0 {
			i.draining = false
			i.settleMu.Unlock()
			return
		}
		ev := i.settles[0]
		i.settles = i.settles[1:]
		cid := ev.Ask.CorrelationID
		now := time.Now()
		for id, a := range i.applied {
			if !a.closedAt.IsZero() && now.Sub(a.closedAt) > settleTombstone {
				delete(i.applied, id)
			}
		}
		stale := ev.Seq <= i.applied[cid].seq
		if !stale {
			if i.applied == nil {
				i.applied = map[string]appliedSettle{}
			}
			a := appliedSettle{seq: ev.Seq}
			if ev.Ask.Closed {
				a.closedAt = now
			}
			i.applied[cid] = a
		}
		i.settleMu.Unlock()
		if stale {
			continue // a newer state of this ask was already published
		}

		ctx := i.baseCtx
		items, err := i.store.UnrepliedInboxAsks(ctx, ev.Ask.CorrelationID)
		if err != nil {
			log.Printf("inbox: settle %s: %v", ev.Ask.CorrelationID, err)
			continue
		}
		answerable := !ev.Ask.Closed && ev.Ask.ToPeerID == human
		resolution, why := "", ""
		if ev.Ask.Closed {
			resolution, why = closeResolution(ev.Ask, ev.Reason, ev.Ask.ToPeerID == human)
		}
		// The human forwarded this ask (delegated it) and it was answered:
		// the answer went to its asker, and the human, kept on the thread like
		// a cc, gets it too, under the item they forwarded. Not an ask, so it
		// never counts as needing them.
		if cc := ccAnswer(ev.Ask, ev.Reason, human); cc != "" && len(items) > 0 {
			i.ccForwarded(ctx, ev.Ask, &items[0], cc)
		}
		for idx := range items {
			item := &items[idx]
			detail := map[string]any{"item_id": item.ID, "answerable": answerable, "reason": ev.Reason, "holder": string(ev.Ask.ToPeerName)}
			i.trace(ctx, item, "inbox_settled", "", detail)
			i.reg.AddEvent(ctx, "inbox_updated", detail)
			// It closed without the human answering: say how (#733).
			if resolution != "" {
				if _, err := i.Resolve(ctx, item, resolution, daemonResolver, "", why); err != nil {
					log.Printf("inbox: settle %s as %s: %v", item.ID, resolution, err)
				}
			}
		}
		if ev.Ask.Closed && ev.Ask.FromPeerID == human {
			i.recordSendClosed(ctx, ev.Ask, ev.Reason, ev.Cancellation)
		}
	}
}

// MarkReplied records that the human answered the item, and with what. The
// reply text is stored on the item for clients to read; the event only says
// that a reply arrived.
func (i *Inbox) MarkReplied(ctx context.Context, item *state.InboxItem, reply state.InboxReply) error {
	changed, err := i.store.MarkInboxReplied(ctx, item.ID, reply)
	if err != nil || !changed {
		return err
	}
	i.trace(ctx, item, "inbox_replied", "", map[string]any{"item_id": item.ID, "surface": reply.Surface})
	i.reg.AddEvent(ctx, "inbox_updated", map[string]any{"item_id": item.ID, "read": true, "replied": true, "surface": reply.Surface})
	return nil
}

// MarkAskReplied records the human's reply on every unreplied inbox item for
// ask cid: the human answered it, from whichever surface or API.
func (i *Inbox) MarkAskReplied(ctx context.Context, cid string, reply state.InboxReply) error {
	items, err := i.store.UnrepliedInboxAsks(ctx, cid)
	if err != nil {
		return err
	}
	for idx := range items {
		if err := i.MarkReplied(ctx, &items[idx], reply); err != nil {
			return err
		}
	}
	return nil
}

// SyncPresence publishes which surfaces are live on the human peer's
// metadata. Called when a surface connects or drops; never on a timer.
func (i *Inbox) SyncPresence(ctx context.Context) {
	i.presenceMu.Lock()
	defer i.presenceMu.Unlock()
	human, _ := i.Human()
	if human == "" {
		return
	}
	surfaces := map[string]any{}
	live := 0
	for _, p := range i.reg.GetAllPeers() {
		if !proto.IsInboxSurface(p) || p.PeerID == human {
			continue
		}
		connected := i.transport.IsConnected(p.PeerID)
		if connected {
			live++
		}
		entry := map[string]any{"live": connected}
		// Quiet hours, where the surface can be held: whether its window is
		// on now, and how many items wait for it (#476).
		if w, ok := i.window(surfaceTarget{name: string(p.DisplayName), peer: p}); ok {
			now := i.now()
			entry["quiet"] = w.Quiet(now)
			if w.Quiet(now) {
				entry["quiet_until"] = w.End(now).Format(time.RFC3339)
			}
			if n, err := i.store.HeldInboxCount(ctx, string(p.DisplayName)); err == nil {
				entry["held"] = n
			}
		}
		surfaces[string(p.DisplayName)] = entry
	}
	for _, s := range i.localSurfaces() {
		if s.Live() {
			live++
		}
		surfaces[s.Name()] = map[string]any{"live": s.Live()}
	}
	_, _ = i.reg.UpdateMetadataByName(ctx, string(human), map[string]any{"surfaces": surfaces, "surfaces_live": live})
}

// CatchUp pushes a surface that just connected the unread items it missed
// while it was offline: those stored so far with no push record for it and
// no live push in flight to it, no older than the newest item it has a record
// for written before liveSince (when it went live again: a live push recorded
// after that never moves the boundary). Only the newest catchUpLimit go,
// oldest first, so a long outage neither floods the surface nor trickles
// stale items in on later connects. Called after the surface's Connect, never
// on a timer.
func (i *Inbox) CatchUp(p *proto.Peer, liveSince time.Time) {
	human, _ := i.Human()
	if human == "" || p == nil || p.PeerID == human || !proto.IsInboxSurface(p) {
		return
	}
	target := surfaceTarget{name: string(p.DisplayName), peer: p}
	filter := state.InboxFilter{UnreadOnly: true, MissedBy: target.name, LiveSince: liveSince, Limit: i.catchUpLimit}
	if !i.cfg.PushesBroadcast(target.name) {
		filter.ExcludeKind = InboxBroadcast
	}
	// Under liveMu every item stored so far has had its live pushes claimed,
	// and every later one will find the surface live: the missed items are
	// those up to this sequence that are not in flight to it.
	i.liveMu.Lock()
	seq, err := i.store.InboxSeq(i.baseCtx)
	i.mu.Lock()
	for key := range i.pushing {
		if key.surface == target.name {
			filter.ExcludeIDs = append(filter.ExcludeIDs, key.item)
		}
	}
	i.mu.Unlock()
	i.liveMu.Unlock()
	if err != nil {
		log.Printf("inbox: catch-up for %s: %v", target.name, err)
		return
	}
	filter.MaxSeq = seq
	i.spawn(func() {
		items, err := i.store.ListInbox(i.baseCtx, filter)
		if err != nil {
			log.Printf("inbox: catch-up for %s: %v", target.name, err)
			return
		}
		now := i.now()
		for n := len(items) - 1; n >= 0 && i.baseCtx.Err() == nil; n-- {
			if !i.claimPush(i.baseCtx, items[n].ID, target.name) {
				continue
			}
			// A reconnect in the surface's quiet window holds what it
			// missed, as a live Store would have.
			if i.holds(&items[n], target, now) {
				i.hold(&items[n], target, now)
				continue
			}
			i.push(&items[n], target)
		}
	})
	// A reconnect is a release trigger too: outside its window the backlog
	// goes now, inside it the surface is told again when to come back.
	i.SurfaceRelease(p)
}

// Close cancels in-flight pushes and waits for them; later Stores push nothing.
func (i *Inbox) Close() {
	if i == nil {
		return
	}
	i.closeMu.Lock()
	i.closed = true
	i.closeMu.Unlock()
	i.cancel()
	i.wg.Wait()
}

// threadable keeps cid only when it names an ask the human is party to that
// the tracker still holds (open, or closed within its TTL). The check is in
// memory; a stale or foreign cid yields an unthreaded item, never an error,
// and never touches the ask.
func (i *Inbox) threadable(cid string) string {
	if cid == "" || i.asks == nil {
		return ""
	}
	ask, ok := i.asks.Get(cid)
	human, _ := i.Human()
	if !ok || (ask.FromPeerID != human && ask.ToPeerID != human) {
		return ""
	}
	return cid
}

// progressThread keeps cid as a progress notify's thread when it names an
// open ask between the human and sender, its asker or current holder, so a
// peer outside the ask cannot post into the human's thread and nothing posts
// under an ask already closed. One snapshot answers every test: the ask can
// be pruned at any moment. Like threadable, a cid that does not qualify
// yields an unthreaded item, never an error.
func (i *Inbox) progressThread(cid, sender string) string {
	if cid == "" || sender == "" || i.asks == nil {
		return ""
	}
	ask, ok := i.asks.Get(cid)
	if !ok || ask.Closed {
		return ""
	}
	human, _ := i.Human()
	parties := []proto.PeerID{ask.FromPeerID, ask.ToPeerID}
	if !slices.Contains(parties, human) || !slices.Contains(parties, proto.PeerID(sender)) {
		return ""
	}
	return cid
}

// toOrigin narrows an item's pushes to the surface the human wrote from,
// when the item answers the human's ask or replies in a thread the human
// started (#740): the conversation stays where it began. Recording is not
// narrowed (the item is one inbox item, on every surface). When that
// surface is not live, or the origin is unknown, the item fans out as usual
// so an answer never strands.
func (i *Inbox) toOrigin(ctx context.Context, item *state.InboxItem, targets []surfaceTarget) []surfaceTarget {
	if item.Kind == InboxBroadcast {
		return targets
	}
	origin := pushSurface(i.originSurface(ctx, item))
	if origin == "" {
		return targets
	}
	for _, t := range targets {
		if t.name == origin {
			return []surfaceTarget{t}
		}
	}
	return targets
}

// originSurface is the surface the human sent the message item answers or
// replies to: its thread (an ask of the human's) or its in_reply_to (the
// human's inbox item, message copy, or ask). "" when that is not the
// human's, or was sent with no surface recorded.
func (i *Inbox) originSurface(ctx context.Context, item *state.InboxItem) string {
	human, _ := i.Human()
	ofDelivery := func(traceID string) string {
		if traceID == "" {
			return ""
		}
		msgs, err := i.store.PeerMessagesByTrace(ctx, []string{traceID})
		if err != nil {
			return ""
		}
		for _, m := range msgs {
			if m.FromPeerID == string(human) && m.Surface != "" {
				return m.Surface
			}
		}
		return ""
	}
	if s := ofDelivery(item.CorrelationID); s != "" {
		return s
	}
	ref := item.InReplyTo
	switch {
	case strings.HasPrefix(ref, "inb-"):
		if parent, err := i.store.InboxItem(ctx, ref); err == nil && parent != nil && parent.Direction == state.InboxOut {
			return ofDelivery(parent.TraceID)
		}
	case strings.HasPrefix(ref, "msg-"):
		if m, err := i.store.PeerMessage(ctx, ref); err == nil && m != nil && m.FromPeerID == string(human) {
			return m.Surface
		}
	default:
		return ofDelivery(ref)
	}
	return ""
}

// pushSurface names the push target that serves an origin surface: the
// app and the web both read the dashboard surface today.
func pushSurface(origin string) string {
	switch origin {
	case "ios", "app", "web":
		return "dashboard"
	}
	return origin
}

// surfaceTarget is one surface a push goes to: a peer that renders the inbox,
// or a surface the daemon renders itself.
type surfaceTarget struct {
	name  string
	peer  *proto.Peer
	local LocalSurface
}

// pushTargets are the live surfaces this kind of item goes to.
func (i *Inbox) pushTargets(kind string) []surfaceTarget {
	human, _ := i.Human()
	var out []surfaceTarget
	for _, p := range i.reg.GetAllPeers() {
		if p.PeerID == human || !proto.IsInboxSurface(p) || !i.transport.IsConnected(p.PeerID) {
			continue
		}
		out = append(out, surfaceTarget{name: string(p.DisplayName), peer: p})
	}
	for _, s := range i.localSurfaces() {
		if s.Live() {
			out = append(out, surfaceTarget{name: s.Name(), local: s})
		}
	}
	if kind == InboxBroadcast {
		kept := out[:0]
		for _, t := range out {
			if i.cfg.PushesBroadcast(t.name) {
				kept = append(kept, t)
			}
		}
		out = kept
	}
	sort.Slice(out, func(a, b int) bool { return out[a].name < out[b].name })
	return out
}

func (i *Inbox) spawn(f func()) bool {
	i.closeMu.Lock()
	defer i.closeMu.Unlock()
	if i.closed {
		return false
	}
	i.wg.Add(1)
	go func() {
		defer i.wg.Done()
		f()
	}()
	return true
}

// push renders item on one surface and records the outcome. The caller has
// claimed the push; push releases the claim once the outcome is recorded. A daemon-rendered
// surface reports its own receipt. A surface that declared inbox_surface gets
// an inbox_item frame and must ack it; a legacy bridge gets today's notify
// frame, which proves only the socket write.
func (i *Inbox) push(item *state.InboxItem, target surfaceTarget) {
	defer i.release(item.ID, target.name)
	i.recordPush(item, target.name, i.deliver(item, target))
}

// deliver renders item on one surface and reports the outcome, recording
// nothing: push records it for item, a digest for each item it carries.
func (i *Inbox) deliver(item *state.InboxItem, target surfaceTarget) pushOutcome {
	ctx, cancel := context.WithTimeout(i.baseCtx, i.pushTimeout+5*time.Second)
	defer cancel()
	name, surface := target.name, target.peer

	if target.local != nil {
		pushCtx, cancelPush := context.WithTimeout(ctx, i.pushTimeout)
		defer cancelPush()
		out := pushOutcome{verified: true}
		if out.err = target.local.Push(pushCtx, item); out.err != nil {
			out.errorClass = "network"
			if errors.Is(out.err, context.DeadlineExceeded) {
				out.errorClass = "no_receipt"
			}
		}
		return out
	}

	if !proto.HasCapability(surface.Metadata, proto.CapInboxSurface) {
		err := i.transport.Send(ctx, surface.PeerID, legacyInboxFrame(item, surface))
		return pushOutcome{verified: false, err: err, errorClass: "network"}
	}

	ref := ""
	if item.CorrelationID != "" {
		var err error
		if ref, err = i.store.InboxThreadRef(ctx, item.CorrelationID, name); err != nil {
			log.Printf("inbox: thread ref for %s on %s: %v", item.ID, name, err)
		}
	} else if strings.HasPrefix(item.InReplyTo, "inb-") {
		// Mail opens no thread: a reply is anchored at the item it answers.
		var err error
		if ref, err = i.store.InboxItemRef(ctx, item.InReplyTo, name); err != nil {
			log.Printf("inbox: reply ref for %s on %s: %v", item.ID, name, err)
		}
	}
	frame := map[string]any{
		"type":         string(proto.FrameInboxItem),
		"delivery_id":  item.ID,
		"item":         i.labelWire(item, inboxItemWire(item)),
		"reply_to_ref": ref,
	}
	ack, err := i.transport.SendAndWaitDeliveryAck(ctx, surface.PeerID, frame, i.pushTimeout)
	switch {
	case err != nil:
		return pushOutcome{verified: true, err: err, errorClass: "network"}
	case ack == nil:
		return pushOutcome{verified: true, err: errors.New("no receipt"), errorClass: "no_receipt"}
	}
	status, _ := ack["status"].(string)
	errorClass, _ := ack["error_class"].(string)
	out := pushOutcome{verified: true, refs: receiptRefs(ack)}
	if status != state.PushPushed {
		if errorClass == "" {
			errorClass = "other"
		}
		out.err, out.errorClass = errors.New(status), errorClass
	}
	return out
}

type pushKey struct{ item, surface string }

// claim takes the push of item to surface; false while another is in flight.
func (i *Inbox) claim(itemID, surface string) bool {
	key := pushKey{itemID, surface}
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, busy := i.pushing[key]; busy {
		return false
	}
	i.pushing[key] = struct{}{}
	return true
}

func (i *Inbox) release(itemID, surface string) {
	i.mu.Lock()
	delete(i.pushing, pushKey{itemID, surface})
	i.mu.Unlock()
}

// claimPush claims a catch-up push, which goes once per item and surface: it
// fails while another push of the item is in flight and once one is recorded.
// An unreadable record does not block the push: a duplicate beats a loss.
func (i *Inbox) claimPush(ctx context.Context, itemID, surface string) bool {
	if !i.claim(itemID, surface) {
		return false
	}
	item, err := i.store.InboxItem(ctx, itemID)
	if err != nil {
		log.Printf("inbox: push record for %s on %s: %v", itemID, surface, err)
		return true
	}
	if item != nil && item.PushedTo(surface) {
		i.release(itemID, surface)
		return false
	}
	return true
}

// receiptRefs lists the messages a surface rendered, first (the thread
// anchor) first. A failed push can still carry the refs of a partial render.
func receiptRefs(ack map[string]any) []string {
	var refs []string
	if ref, _ := ack["surface_ref"].(string); ref != "" {
		refs = append(refs, ref)
	}
	list, _ := ack["surface_refs"].([]any)
	for _, v := range list {
		if ref, _ := v.(string); ref != "" && (len(refs) == 0 || ref != refs[0]) {
			refs = append(refs, ref)
		}
	}
	return refs
}

type pushOutcome struct {
	verified   bool
	refs       []string
	err        error
	errorClass string
}

// recordPush writes the push record and its trace stage. It uses its own short
// context so an outcome observed during shutdown is still recorded; Close
// waits for it before the store closes.
func (i *Inbox) recordPush(item *state.InboxItem, surface string, out pushOutcome) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	push := state.InboxPush{Surface: surface, Status: state.PushPushed}
	if len(out.refs) > 0 {
		push.SurfaceRef, push.Refs = out.refs[0], out.refs[1:]
	}
	detail := map[string]any{"item_id": item.ID, "surface": surface, "verified": out.verified}
	stage, status := "surface_pushed", ""
	if out.err != nil {
		push.Status, push.ErrorClass = state.PushFailed, out.errorClass
		detail["error_class"] = out.errorClass
		stage, status = "surface_failed", "fail"
	}
	if err := i.store.RecordInboxPush(ctx, item.ID, push); err != nil {
		log.Printf("inbox: record push %s on %s: %v", item.ID, surface, err)
	}
	i.trace(ctx, item, stage, status, detail)
}

func (i *Inbox) trace(ctx context.Context, item *state.InboxItem, stage, status string, detail map[string]any) {
	human, _ := i.Human()
	if err := i.store.RecordTrace(ctx, item.TraceID, item.TraceKind, stage, status, item.TraceID, string(human), item.FromPeerID, detail); err != nil {
		log.Printf("inbox: trace %s %s: %v", item.ID, stage, err)
	}
}

// inboxItemWire is the item as surfaces see it.
// SetLabeler gives pushed items their parties' labels (#832): a bridge's
// header reads "Orchestrator" as the app does, not @orchestrator-claude-code.
func (i *Inbox) SetLabeler(labels func(id string) string) {
	i.mu.Lock()
	i.labels = labels
	i.mu.Unlock()
}

// labelWire adds the item's from_label and to_label to its wire form.
func (i *Inbox) labelWire(item *state.InboxItem, wire map[string]any) map[string]any {
	i.mu.RLock()
	labels := i.labels
	i.mu.RUnlock()
	if labels == nil {
		return wire
	}
	if l := labels(item.FromPeerID); l != "" {
		wire["from_label"] = l
	}
	if l := labels(item.ToPeerID); l != "" {
		wire["to_label"] = l
	}
	return wire
}

func inboxItemWire(item *state.InboxItem) map[string]any {
	wire := map[string]any{
		"id": item.ID, "kind": item.Kind, "from": item.FromName, "from_peer_id": item.FromPeerID,
		"text": item.Text, "created_at": item.CreatedAt,
	}
	if item.CorrelationID != "" {
		wire["correlation_id"] = item.CorrelationID
	}
	if len(item.Attachments) > 0 {
		wire["attachments"] = item.Attachments
	}
	if item.Question != nil {
		wire["question"] = item.Question
	}
	if item.Resolution != "" {
		wire["resolution"] = item.Resolution
	}
	return wire
}

// legacyInboxFrame renders an item for a bridge that predates inbox_item: the
// notify/ask frame it already understands.
func legacyInboxFrame(item *state.InboxItem, surface *proto.Peer) map[string]any {
	typ := proto.FrameNotify
	switch item.Kind {
	case InboxAsk:
		typ = proto.FrameAsk
	case InboxBroadcast:
		typ = proto.FrameBroadcast
	}
	frame := map[string]any{
		"type": string(typ), "from_peer": item.FromName, "to_peer": string(surface.DisplayName),
		"text": item.Text,
	}
	if item.Kind == InboxAsk {
		frame["correlation_id"] = item.CorrelationID
		if item.Question != nil {
			frame["question"] = item.Question
		}
	}
	if len(item.Attachments) > 0 {
		frame["attachments"] = item.Attachments
	}
	return frame
}

// humanNameRe is the display-name rule every peer obeys (hub/ws.go).
var humanNameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// RegisterHumanPeer registers the daemon-owned human peer and points the
// registry's surface alias at it. The durable mapping keeps its peer_id stable
// across restarts. It is in-process, so liveness sweeps never demote it: the
// inbox always accepts, and live surfaces are published as metadata.
func RegisterHumanPeer(ctx context.Context, reg *peer.Registry, name, machine string) (proto.PeerID, proto.DisplayName, error) {
	if !humanNameRe.MatchString(name) {
		log.Printf("WARNING human.name %q is not a valid peer name; using \"human\"", name)
		name = "human"
	}
	path := "/human"
	display := proto.DisplayName(name)
	id, assigned, err := reg.AllocateAndRegister(ctx, peer.AllocateParams{
		Circle:               "default",
		Backend:              proto.AgentHuman,
		Role:                 proto.RoleHuman,
		Path:                 &path,
		PreferredDisplayName: &display,
		Machine:              machine,
		Metadata:             map[string]any{"in_process": true},
	})
	if err != nil {
		return "", "", err
	}
	reg.SetHumanPeer(id)
	return id, assigned, nil
}

// answeredByDefault reports whether a question's recorded answer is the one
// only its timer commits: every default answer is timed_out, a tool
// permission's included (#1278).
func answeredByDefault(ask *Ask) bool {
	return ask != nil && ask.Answer != nil && ask.Answer.Outcome == "timed_out"
}
