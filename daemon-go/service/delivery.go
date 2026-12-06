package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// ============================================================================
// PeerDelivery — application service that composes registry access-check +
// transport choice (ACP-before-WS) + ask/notify lifecycle + queued-delivery
// fallback. Port of repowire/daemon/peer_delivery.py (PeerDeliveryService).
//
// The WS path and experiment-gated ACP subprocess path are both live. ACP is
// selected only when Transport.ACPRoute validates a target's route metadata;
// every other target falls through to WS.
//
// The router (*MessageRouter) speaks only WS; transport CHOICE lives here. The
// AskTracker owns ask lifecycle; PeerDelivery delivers an already-registered ask
// and, for ACP completion, stashes/redelivers replies.
// ============================================================================

// defaultQueueTTLSeconds / defaultQueueMax mirror the Python QueuedDelivery
// store defaults (config.queued_delivery_ttl_seconds / max_per_peer). The daemon
// overrides them via WithQueueConfig; these are the fallback.
const (
	defaultQueueTTLSeconds = 24 * 60 * 60.0 // 24h
	defaultQueueMax        = 50
)

// seedSettleWait / seedSettlePoll mirror seed_gate.py: hold a WS pane injection
// while the recipient is still pending_first_turn, bounded so a seed that never
// settles cannot wedge delivery forever (a possible interleave beats a stall).
const (
	seedSettleWait = 25 * time.Second
	seedSettlePoll = 500 * time.Millisecond
)

// accessRegistry is the subset of *peer.Registry that PeerDelivery calls.
//
// CheckAccess resolves+authorizes a (from,to) pair (the Python ValueError →
// unknown/ambiguous/forbidden is returned as a non-nil error). The rest mirror
// the registry methods the Tier-1 routes use.
//
// A small adapter makes *peer.Registry satisfy this context-aware seam. Keeping
// it narrow also keeps delivery tests hermetic.
type accessRegistry interface {
	// CheckAccess returns (from, to, err). from is nil for an unknown sender
	// (Python notify behavior: unresolved senders proceed). A non-nil err is the
	// unknown-target / circle-violation / ambiguous-name rejection.
	CheckAccess(ctx context.Context, fromPeer, toPeer string, bypassCircle bool, circle *string) (from, to *proto.Peer, err error)
	GetPeer(id proto.PeerID) (*proto.Peer, bool)
	GetAllPeers() []*proto.Peer
	AddEvent(ctx context.Context, typ string, payload map[string]any) (eventID string)
	MarkOffline(ctx context.Context, id proto.PeerID, terminal bool) (int, error)
}

// queuedDeliveryStore is the durable fallback queue. *state.Store satisfies it.
// When nil, a no-live-transport notify fails loud (returns the TransportError)
// instead of silently dropping.
type queuedDeliveryStore interface {
	EnqueueDelivery(ctx context.Context, d state.QueuedDelivery, ttlSeconds float64, maxPerPeer int, now time.Time) (*state.QueuedDelivery, error)
}

// PeerDelivery coordinates peer-to-peer delivery across WS and ACP. Mirrors
// PeerDeliveryService.
type PeerDelivery struct {
	reg       accessRegistry
	router    *MessageRouter
	transport Transport
	asks      *AskTracker
	store     queuedDeliveryStore
	ops       *state.Store

	queueTTLSeconds float64
	queueMax        int
	recall          *orchestratorRecall
	// inbox, when wired, owns delivery to the human peer: a message to the
	// human is stored there instead of written to a socket.
	inbox *Inbox
	// messages, when wired, records every message to an agent peer so its
	// frame can carry a message_id (nil: nothing is recorded).
	messages *Messages
	// askClosed, when set, is told about every ask this delivery closes on a
	// runtime's behalf, so those closes are journaled like an ack's.
	askClosed AskClosedFunc

	// closeMu/closed/wg/closeCh track the deferBroadcastUntilSeedSettled
	// goroutines so Close can join them without waiting out a 25s seed-gate
	// poll. See Close and awaitSeedSettled.
	closeMu sync.Mutex
	closed  bool
	wg      sync.WaitGroup
	closeCh chan struct{}
}

// WithInbox routes delivery to the human peer through inbox.
func (d *PeerDelivery) WithInbox(inbox *Inbox) *PeerDelivery {
	d.inbox = inbox
	if d.router != nil && inbox != nil {
		d.router.human = inbox
	}
	return d
}

// WithMessages records messages to agent peers in messages.
// AskClosedFunc records a closed ask: reason is its close reason, reply the
// text the asker gets (or the error), delivered whether the asker has it now.
type AskClosedFunc func(ctx context.Context, ask *Ask, reason, reply string, delivered bool)

// OnAskClosed installs the recorder for asks closed on the daemon's side (a
// runtime's answer), the same one the hub's ack paths use.
func (d *PeerDelivery) OnAskClosed(f AskClosedFunc) *PeerDelivery {
	d.askClosed = f
	return d
}

func (d *PeerDelivery) WithMessages(messages *Messages) *PeerDelivery {
	d.messages = messages
	return d
}

// MessageMode is how messages reach p: its Messages mode, except that a peer
// whose transport gives it no read_message is always pushed. An ACP session
// is started without MCP tools, so it could not fetch a nudged body.
func (d *PeerDelivery) MessageMode(ctx context.Context, p *proto.Peer) string {
	if p == nil {
		return MessageDeliveryPush
	}
	if decision, ok := d.transport.ACPRoute(p); ok && decision != nil {
		return MessageDeliveryPush
	}
	return d.messages.Mode(ctx, p)
}

func (d *PeerDelivery) WithOrchestratorRecall(settings config.OrchestratorRecallConfig) *PeerDelivery {
	d.recall = newOrchestratorRecall(settings)
	return d
}

// NewPeerDelivery wires the delivery service. store may be nil (queued-delivery
// fallback disabled → no-live-transport is a fail-loud error). asks may be nil
// (the scheduled-ask helper then errors).
//
// reg and store use the narrow seams above so tests can provide in-memory fakes.
func NewPeerDelivery(reg accessRegistry, router *MessageRouter, transport Transport, asks *AskTracker, store queuedDeliveryStore) *PeerDelivery {
	return &PeerDelivery{
		reg:             reg,
		router:          router,
		transport:       transport,
		asks:            asks,
		store:           store,
		queueTTLSeconds: defaultQueueTTLSeconds,
		queueMax:        defaultQueueMax,
		closeCh:         make(chan struct{}),
	}
}

// WithQueueConfig overrides the queued-delivery ttl/cap (the daemon supplies its
// configured values). Returns the receiver for chaining.
func (d *PeerDelivery) WithQueueConfig(ttlSeconds float64, maxPerPeer int) *PeerDelivery {
	d.queueTTLSeconds = ttlSeconds
	d.queueMax = maxPerPeer
	return d
}

// WithOperationStore enables durable ACP-ask recovery. The state store is already
// the daemon's operation and queued-delivery owner, so no second persistence seam
// is needed.
func (d *PeerDelivery) WithOperationStore(store *state.Store) *PeerDelivery {
	d.ops = store
	return d
}

// ----------------------------------------------------------------------------
// Result/param types (delivery-owned, per the authoritative spec).
// ----------------------------------------------------------------------------

// NotifyResult is the explicit fire-and-forget notify outcome
// (NotifyDeliveryResult). Reason is honest about what was proven:
// transport_delivered (live WS write), broker_accepted (ACP prompt dispatched),
// recipient_busy, or queued_delivery (no live transport → durable queue).
type NotifyResult struct {
	Status        string // "sent" | "queued"
	DeliveryState string // "delivered" | "queued"
	Reason        string // transport_delivered | broker_accepted | recipient_busy | queued_delivery
	FromPeerID    *proto.PeerID
	FromPeerName  proto.DisplayName
	ToPeerID      proto.PeerID
	ToPeerName    proto.DisplayName
	HookDelivery  map[string]any
	DeliveryID    string
	// MessageID names the recipient's message record ("" for the human, or
	// when no store is wired).
	MessageID string
	Transport string // "ws" | "acp" | "inbox"
	// Inbox is set when the recipient is the human peer: the stored item and
	// the surfaces a push was started on.
	Inbox                 *InboxReceipt
	RepowireSessionID     *string
	FromRepowireSessionID *string
	ToRepowireSessionID   *string
}

// Delivered reports whether the message reached a live transport.
func (r NotifyResult) Delivered() bool { return r.DeliveryState == "delivered" }

// Queued reports whether the message was held in the durable queue.
func (r NotifyResult) Queued() bool { return r.DeliveryState == "queued" }

// AskResult records which transport delivered and the optional hook receipt, so
// callers write truthful delivery-trace stages (pane_injected vs
// injection_failed).
type AskResult struct {
	Transport    string // "ws" | "acp" | "deferred" | "inbox"
	HookDelivery map[string]any
	Inbox        *InboxReceipt
	MessageID    string
}

// ErrThreadNotHuman refuses a thread on a notify to anyone but the human: only
// the inbox threads a notify under an ask.
var ErrThreadNotHuman = errors.New("correlation_id threads a notify only to the human")

// NotifyParams are the inputs to Notify. FromPeer/ToPeer are peer_id or
// display_name as supplied by the caller (CheckAccess resolves them).
type NotifyParams struct {
	FromPeer     string
	ToPeer       string
	Text         string
	BypassCircle bool
	Circle       *string
	Attachments  []map[string]any
	DeliveryID   string
	// SkipSeedGate marks the spawn seed itself: the first prompt that settles a
	// pending_first_turn peer must not wait behind the gate meant to hold other
	// traffic until that seed has landed.
	SkipSeedGate bool
	// CorrelationID marks this notify as a reply on an ask thread. Only the
	// human inbox uses it (to thread the item); it never reaches a WS frame and
	// never opens or closes an ask.
	CorrelationID string
	// InReplyTo is what the sender replied to (state.PeerMessage.InReplyTo).
	InReplyTo string
	// Surface is where the human typed it, when the sender says; see
	// humanSurface.
	Surface string
	// ThreadText is the reply body without the "[ack #cid from @x]" frame, for
	// a recipient that threads natively. Empty means use Text.
	ThreadText string
	// ThreadID is an ask of the human's that this notify reports progress on
	// (#477): the inbox files it under that ask's thread when the ask is
	// threadable and the sender asked or holds it, and unthreaded otherwise.
	// It stays a notify: it never answers, acks or closes the ask. Only a
	// notify to the human may carry one (ErrThreadNotHuman).
	ThreadID string
	// SurfaceRef is the surface's own id for the human's message, so an
	// agent's reply to it can anchor there (a Telegram swipe-reply).
	SurfaceRef string
	// SenderID names an unregistered sender in the inbox: a peer on another
	// machine (proto.RemotePeerID), so the human can reply to its item and
	// it joins that peer's conversation (rfcs/machines.md).
	SenderID proto.PeerID
	// NoFallbackQueue makes a send that may have left an error instead of
	// a queued retry, for callers that promise at most one dispatch
	// (cross-machine notifies). A recipient with no connection, which
	// nothing reached, is still queued as any notify is, and a busy one;
	// both are reported Queued.
	NoFallbackQueue bool
	// Scheduled marks a delivery a schedule fired or the daemon generated
	// (a job completion): it gets no orchestrator recall
	// (rfcs/orchestrator-recall.md).
	Scheduled bool
}

// DeliverAskParams are the inputs to DeliverAsk (the ask is ALREADY registered
// in the AskTracker by the caller).
type DeliverAskParams struct {
	// SenderID names an unregistered sender in the inbox (see NotifyParams).
	SenderID      proto.PeerID
	FromPeer      string
	ToPeer        string
	Text          string
	CorrelationID string
	ReplyTo       *string
	BypassCircle  bool
	Circle        *string
	Attachments   []map[string]any
	Question      map[string]any
	// InReplyTo is what the asker replied to (state.PeerMessage.InReplyTo).
	InReplyTo string
	// Surface is where the human typed it, when the sender says; see
	// humanSurface.
	Surface string
	// OnACPComplete is the ACP reply callback; nil → default (notify the asker /
	// stash on offline). Relevant only when ACPRoute returns a decision.
	OnACPComplete func(ctx context.Context, cid string, reply, errMsg *string)
	// Scheduled marks an ask a schedule or job fired: no orchestrator recall.
	Scheduled bool
	// DeferUnreachable keeps the ask open when its recipient has no live
	// connection, instead of failing it: the open AskTracker row is the
	// queue, as for a busy recipient, and the recipient's Stop hook surfaces
	// it after its next turn. Set for the human's sends, which used to be
	// queued notifies.
	DeferUnreachable bool
}

// ----------------------------------------------------------------------------
// Notify
// ----------------------------------------------------------------------------

// acpPrompt renders a delivery for an ACP session the way the hooks and the
// codex bridge render theirs (proto.FormatInbound, with attachment lines and
// the recall block after), so the agent sees who wrote it and its transcript
// turn can be verified (#692). text is the wire text: an ask over ACP has no
// ack hint, because the prompt's reply answers it.
func (d *PeerDelivery) acpPrompt(from *proto.Peer, fromName proto.DisplayName, target *proto.Peer, typ proto.FrameType, correlationID, messageID, text string, attachments []map[string]any, recall string) string {
	role := ""
	if from != nil && d.router != nil && d.router.human != nil {
		if id, _ := d.router.human.Human(); id == from.PeerID {
			role = string(proto.RoleHuman)
		}
	}
	body := text + proto.FormatAttachments(attachments)
	return proto.FormatInbound(string(fromName), role, string(target.DisplayName), string(typ), correlationID, messageID, body) + proto.RecallBlock(recall)
}

// Notify resolves+authorizes the target via reg.CheckAccess, seed-gates a
// pending_first_turn WS target, records the message for an agent recipient,
// then sends the body (or, to a pull recipient, a nudge) via the chosen
// transport. On a no-live-transport TransportError it marks the peer offline
// and enqueues to the durable queue; if the queue is disabled it returns the
// error (fail loud → 503). deliveryID "" is minted here.
func (d *PeerDelivery) Notify(ctx context.Context, params NotifyParams) (_ NotifyResult, err error) {
	from, target, err := d.reg.CheckAccess(ctx, params.FromPeer, params.ToPeer, params.BypassCircle, params.Circle)
	if err != nil {
		return NotifyResult{}, err
	}
	// The registry gates this too; repeated here so a fake registry in tests
	// and any future registry seam cannot route inbound work past the verdict.
	if err := proto.RequireAddressable(from, target); err != nil {
		return NotifyResult{}, err
	}
	if params.DeliveryID == "" {
		params.DeliveryID = NewNotifyDeliveryID()
	}

	fromName := proto.DisplayName(params.FromPeer)
	var fromID *proto.PeerID
	if from != nil {
		fromName = from.DisplayName
		id := from.PeerID
		fromID = &id
	} else if params.SenderID != "" {
		id := params.SenderID
		fromID = &id
	}
	if d.inbox.Owns(target) {
		return d.notifyInbox(ctx, params, fromID, fromName, target)
	}
	if params.ThreadID != "" {
		return NotifyResult{}, ErrThreadNotHuman
	}

	if !params.SkipSeedGate {
		d.gateOnSeedSettled(ctx, target)
	}
	// Recall is delivery context, not message text: it is never recorded,
	// it rides the frame beside the body, and its hits count as shown only
	// once a transport accepts the delivery (rfcs/orchestrator-recall.md).
	recall := d.recall.For(params.Text, from, params.FromPeer, target, params.Scheduled)
	if err := frameFits(params.Text, params.Attachments, recall.Text); err != nil {
		return NotifyResult{}, err
	}
	// A reply is stored as its body: the "[ack #cid from @x]" frame is wire
	// text for the session, and the message carries the same facts as fields
	// (kind reply, correlation_id, from).
	kind, stored := state.MessageNotify, params.Text
	if params.CorrelationID != "" {
		kind = state.MessageReply
		if params.ThreadText != "" {
			stored = params.ThreadText
		}
	}
	msg := d.messages.Record(ctx, state.PeerMessage{
		Kind: kind, PeerID: string(target.PeerID), PeerName: string(target.DisplayName),
		FromPeerID: peerIDString(fromID), FromName: string(fromName), CorrelationID: params.CorrelationID,
		TraceID: params.DeliveryID, Text: stored, Attachments: params.Attachments, InReplyTo: params.InReplyTo,
		Surface: d.humanSurface(from, params.FromPeer, params.Surface),
	})
	defer func() {
		if err != nil {
			d.messages.Discard(ctx, msg)
		}
	}()
	// The human's own notify is part of their conversation (#740): recorded
	// once it went out. A reply (an ack or decline) is the ask's answer.
	if d.inbox != nil && kind == state.MessageNotify && from != nil {
		if human, _ := d.inbox.Human(); human != "" && from.PeerID == human {
			surface := d.humanSurface(from, params.FromPeer, params.Surface)
			// What the human wrote, before the wire text below adds the
			// agent's "(replying to …)" line.
			sent := params
			defer func() {
				if err == nil {
					d.inbox.RecordOutboundNotify(ctx, sent.DeliveryID, target, sent.Text, surface, sent.SurfaceRef, sent.InReplyTo)
					// Pushed into the agent's context before the item existed:
					// its read receipt is recorded now.
					if msg != nil && msg.ReadAt != "" {
						d.inbox.MarkSentRead(ctx, sent.DeliveryID)
					}
				}
			}()
		}
	}
	var pull bool
	// The spawn seed starts the session, before the peer could choose a mode
	// or act on a nudge: it is always pushed.
	params.Text, pull = wireText(msg, d.ReplyContext(ctx, params.InReplyTo, target.PeerID)+params.Text, !params.SkipSeedGate && d.MessageMode(ctx, target) == MessageDeliveryPull)
	if pull {
		params.Attachments = nil
	}
	fromSessionID := d.sessionIDForPeer(ctx, fromID)
	toSessionID := d.sessionIDForPeer(ctx, &target.PeerID)

	if decision, ok := d.transport.ACPRoute(target); ok && decision != nil {
		prompt := d.acpPrompt(from, fromName, target, proto.FrameNotify, "", messageID(msg), params.Text, params.Attachments, recall.Text)
		if err := decision.Prompt(prompt, func(_ ACPPromptResult, err error) {
			if err != nil {
				log.Printf("delivery: ACP notify to %s failed: %v", target.PeerID, err)
			}
		}); err != nil {
			return NotifyResult{}, err
		}
		d.markPushed(ctx, msg, pull)
		recall.Shown()
		return NotifyResult{
			Status:                "sent",
			DeliveryState:         "delivered",
			Reason:                "broker_accepted",
			FromPeerID:            fromID,
			FromPeerName:          fromName,
			ToPeerID:              target.PeerID,
			ToPeerName:            target.DisplayName,
			DeliveryID:            params.DeliveryID,
			MessageID:             messageID(msg),
			Transport:             "acp",
			RepowireSessionID:     toSessionID,
			FromRepowireSessionID: fromSessionID,
			ToRepowireSessionID:   toSessionID,
		}, nil
	}
	if wsRecipientBusy(target) {
		return d.queueNotify(ctx, params, fromID, fromName, target, msg,
			fmt.Errorf("peer %s is busy and durable queue is unavailable", target.DisplayName), true, pull)
	}

	hookDelivery, err := d.router.SendNotification(
		ctx, SenderOf(from, params.FromPeer), target.PeerID, target.DisplayName,
		proto.DisplayName(params.ToPeer), params.Text, params.Attachments, params.DeliveryID, messageID(msg), recall.Text,
	)
	if err != nil {
		if errors.Is(err, ErrNotConnected) || (!params.NoFallbackQueue && errors.Is(err, ErrTransportUnavailable)) {
			return d.queueNotify(ctx, params, fromID, fromName, target, msg, err, false, pull)
		}
		return NotifyResult{}, err
	}
	d.markPushed(ctx, msg, pull)
	// A notify receipt that reports failure is returned, not raised: the
	// recall was not shown, so it uses up nothing.
	if !receiptFailed(hookDelivery) {
		recall.Shown()
	}

	return NotifyResult{
		Status:                "sent",
		DeliveryState:         "delivered",
		Reason:                "transport_delivered",
		FromPeerID:            fromID,
		FromPeerName:          fromName,
		ToPeerID:              target.PeerID,
		ToPeerName:            target.DisplayName,
		HookDelivery:          hookDelivery,
		DeliveryID:            params.DeliveryID,
		MessageID:             messageID(msg),
		Transport:             "ws",
		RepowireSessionID:     toSessionID,
		FromRepowireSessionID: fromSessionID,
		ToRepowireSessionID:   toSessionID,
	}, nil
}

// notifyInbox stores a notify (or a threaded reply) in the human inbox. The
// item is durable once stored, so the result is delivered whether or not a
// surface is live; pushes to surfaces continue in the background.
func (d *PeerDelivery) notifyInbox(ctx context.Context, params NotifyParams, fromID *proto.PeerID, fromName proto.DisplayName, target *proto.Peer) (NotifyResult, error) {
	deliveryID := params.DeliveryID
	kind, traceID, traceKind, text := InboxNotify, deliveryID, "notify", params.Text
	if params.CorrelationID != "" {
		// A reply on an ask thread joins that ask's trace.
		kind, traceID, traceKind = InboxAnswer, params.CorrelationID, "ask"
		if params.ThreadText != "" {
			text = params.ThreadText
		}
	}
	receipt, err := d.inbox.Store(ctx, InboxStoreParams{
		Kind: kind, TraceID: traceID, TraceKind: traceKind,
		FromPeerID: peerIDString(fromID), FromName: string(fromName),
		CorrelationID: params.CorrelationID, ProgressOn: params.ThreadID, Text: text, Attachments: params.Attachments,
		InReplyTo: params.InReplyTo,
	})
	if err != nil {
		return NotifyResult{}, err
	}
	return NotifyResult{
		Status:        "sent",
		DeliveryState: "delivered",
		Reason:        "inbox_stored",
		FromPeerID:    fromID,
		FromPeerName:  fromName,
		ToPeerID:      target.PeerID,
		ToPeerName:    target.DisplayName,
		HookDelivery:  inboxHookDelivery(receipt),
		DeliveryID:    deliveryID,
		Transport:     "inbox",
		Inbox:         &receipt,
	}, nil
}

// inboxHookDelivery is the receipt in the shape callers already record:
// recordDeliveryOutcome reads status, and the inbox has written its own stage.
func inboxHookDelivery(receipt InboxReceipt) map[string]any {
	surfaces := receipt.Surfaces
	if surfaces == nil {
		surfaces = []string{}
	}
	return map[string]any{"status": "inbox_stored", "item_id": receipt.ItemID, "surfaces": surfaces}
}

// queueAsk puts a deferred ask in the durable queue for its recipient, as
// queueNotify does a notify. Best effort: the open ask still reaches the
// recipient through its Stop hook if nothing could be queued.
func (d *PeerDelivery) queueAsk(ctx context.Context, params DeliverAskParams, from *proto.Peer, target *proto.Peer, msg *state.PeerMessage, pull bool) {
	if d.store == nil {
		return
	}
	var fromID *string
	fromName := params.FromPeer
	if from != nil {
		id := string(from.PeerID)
		fromID, fromName = &id, string(from.DisplayName)
	}
	attachments := params.Attachments
	if attachments == nil {
		attachments = []map[string]any{}
	}
	cid := params.CorrelationID
	if _, err := d.store.EnqueueDelivery(ctx, state.QueuedDelivery{
		PeerID:            string(target.PeerID),
		RepowireSessionID: d.sessionIDForPeer(ctx, &target.PeerID),
		Kind:              state.DeliveryAsk,
		FromPeerID:        fromID,
		FromPeerName:      fromName,
		ToPeerName:        string(target.DisplayName),
		CorrelationID:     &cid,
		Text:              params.Text,
		Attachments:       attachments,
		Metadata:          messageMetadata(msg, pull),
	}, d.queueTTLSeconds, d.queueMax, time.Time{}); err != nil {
		log.Printf("delivery: queue deferred ask %s for %s: %v", cid, target.PeerID, err)
	}
}

// queueNotify is the no-live-transport fallback: mark the peer offline, enqueue
// to the durable queue, and return a queued result. If the queue is disabled
// (store nil, or EnqueueDelivery returns nil because cap/ttl <= 0) the original
// transport error propagates — fail loud, never silently drop.
func (d *PeerDelivery) queueNotify(
	ctx context.Context,
	params NotifyParams,
	fromID *proto.PeerID,
	fromName proto.DisplayName,
	target *proto.Peer,
	msg *state.PeerMessage,
	transportErr error,
	recipientBusy bool,
	pull bool,
) (NotifyResult, error) {
	if !recipientBusy {
		d.markTransportUnreachable(ctx, target, "notify", transportErr)
	}

	if d.store == nil {
		return NotifyResult{}, transportErr
	}
	var fromIDStr *string
	if fromID != nil {
		s := string(*fromID)
		fromIDStr = &s
	}
	attachments := params.Attachments
	if attachments == nil {
		attachments = []map[string]any{}
	}
	queued, err := d.store.EnqueueDelivery(ctx, state.QueuedDelivery{
		DeliveryID:        params.DeliveryID, // the trace's id, so the queue answers for it
		PeerID:            string(target.PeerID),
		RepowireSessionID: d.sessionIDForPeer(ctx, &target.PeerID),
		Kind:              state.DeliveryNotify,
		FromPeerID:        fromIDStr,
		FromPeerName:      string(fromName),
		ToPeerName:        string(target.DisplayName),
		Text:              params.Text,
		Attachments:       attachments,
		Metadata:          messageMetadata(msg, pull),
	}, d.queueTTLSeconds, d.queueMax, time.Time{})
	if err != nil {
		return NotifyResult{}, err
	}
	if queued == nil {
		// Queue disabled (cap/ttl <= 0): nothing durable was written. Fail loud.
		return NotifyResult{}, transportErr
	}

	d.reg.AddEvent(ctx, "notification", map[string]any{
		"from":              string(fromName),
		"to":                string(target.DisplayName),
		"text":              params.Text,
		"from_peer_id":      fromIDStr,
		"to_peer_id":        string(target.PeerID),
		"delivery_status":   "queued",
		"delivery_state":    "queued",
		"queue_delivery_id": queued.DeliveryID,
		"attachments":       attachments,
	})

	reason := "queued_delivery"
	if recipientBusy {
		reason = "recipient_busy"
	}
	return NotifyResult{
		Status:                "queued",
		DeliveryState:         "queued",
		Reason:                reason,
		FromPeerID:            fromID,
		FromPeerName:          fromName,
		ToPeerID:              target.PeerID,
		ToPeerName:            target.DisplayName,
		DeliveryID:            params.DeliveryID,
		MessageID:             messageID(msg),
		RepowireSessionID:     d.sessionIDForPeer(ctx, &target.PeerID),
		FromRepowireSessionID: d.sessionIDForPeer(ctx, fromID),
		ToRepowireSessionID:   d.sessionIDForPeer(ctx, &target.PeerID),
	}, nil
}

func (d *PeerDelivery) sessionIDForPeer(ctx context.Context, peerID *proto.PeerID) *string {
	if d.ops == nil || peerID == nil || *peerID == "" {
		return nil
	}
	bindings, err := d.ops.ListBindingsByPeer(ctx, string(*peerID))
	if err != nil || len(bindings) == 0 {
		return nil
	}
	id := bindings[0].RepowireSessionID
	return &id
}

// markPushed records that msg's body reached its recipient: a full push the
// transport accepted. A nudge leaves it unread until fetched.
func (d *PeerDelivery) markPushed(ctx context.Context, msg *state.PeerMessage, pull bool) {
	if !pull {
		d.messages.MarkRead(ctx, msg)
	}
}

func messageID(msg *state.PeerMessage) string {
	if msg == nil {
		return ""
	}
	return msg.ID
}

// messageMetadata carries msg's id on a queued delivery, so the replayed frame
// names it too, and whether the queued text is only a nudge (pull), so its
// replay does not count as the message read.
func messageMetadata(msg *state.PeerMessage, pull bool) map[string]any {
	if msg == nil {
		return nil
	}
	meta := map[string]any{"message_id": msg.ID}
	if pull {
		meta[QueuedNudgeKey] = true
	}
	return meta
}

// QueuedNudgeKey marks a queued delivery whose text is a nudge, not the body.
const QueuedNudgeKey = "nudge"

// ----------------------------------------------------------------------------
// DeliverAsk
// ----------------------------------------------------------------------------

// DeliverAsk delivers an ALREADY-REGISTERED ask (caller registers in the
// AskTracker first). CheckAccess → seed-gate → transport choice. A
// *DeliveryInjectionError propagates unchanged (the route records
// injection_failed + 503; the peer is NOT marked unreachable — the socket is
// alive). A genuine TransportError (no live socket) marks the peer offline and
// propagates.
func (d *PeerDelivery) DeliverAsk(ctx context.Context, params DeliverAskParams) (_ AskResult, err error) {
	from, target, err := d.reg.CheckAccess(ctx, params.FromPeer, params.ToPeer, params.BypassCircle, params.Circle)
	if err != nil {
		return AskResult{}, err
	}
	if err := proto.RequireAddressable(from, target); err != nil {
		return AskResult{}, err
	}

	fromName := proto.DisplayName(params.FromPeer)
	if from != nil {
		fromName = from.DisplayName
	}
	if d.inbox.Owns(target) {
		receipt, err := d.inbox.Store(ctx, InboxStoreParams{
			Kind: InboxAsk, TraceID: params.CorrelationID, TraceKind: "ask",
			FromPeerID: firstNonEmpty(stringValuePeer(from), string(params.SenderID)), FromName: string(fromName),
			CorrelationID: params.CorrelationID, Text: params.Text,
			Attachments: params.Attachments, Question: params.Question, InReplyTo: params.InReplyTo,
		})
		if err != nil {
			return AskResult{}, err
		}
		return AskResult{Transport: "inbox", HookDelivery: inboxHookDelivery(receipt), Inbox: &receipt}, nil
	}

	d.gateOnSeedSettled(ctx, target)
	recall := d.recall.For(params.Text, from, params.FromPeer, target, params.Scheduled)
	if err := frameFits(params.Text, params.Attachments, recall.Text); err != nil {
		return AskResult{}, err
	}
	msg := d.messages.Record(ctx, state.PeerMessage{
		Kind: state.MessageAsk, PeerID: string(target.PeerID), PeerName: string(target.DisplayName),
		FromPeerID: stringValuePeer(from), FromName: string(fromName), CorrelationID: params.CorrelationID,
		TraceID: params.CorrelationID, Text: params.Text, Attachments: params.Attachments, Question: params.Question,
		InReplyTo: params.InReplyTo, Surface: d.humanSurface(from, params.FromPeer, params.Surface),
	})
	defer func() {
		if err != nil {
			d.messages.Discard(ctx, msg)
		}
	}()
	var pull bool
	params.Text, pull = wireText(msg, d.ReplyContext(ctx, params.InReplyTo, target.PeerID)+params.Text, d.MessageMode(ctx, target) == MessageDeliveryPull)
	if pull {
		params.Attachments = nil
	}

	if decision, ok := d.transport.ACPRoute(target); ok && decision != nil {
		generation := 0 // this assignment's; a delegation hop has already moved the ask
		if d.asks != nil {
			if ask, ok := d.asks.Get(params.CorrelationID); ok {
				generation = ask.Generation
			}
		}
		opID, err := d.recordACPAsk(ctx, params.CorrelationID, params.FromPeer, from, target)
		if err != nil {
			return AskResult{}, err
		}
		callback := params.OnACPComplete
		if callback == nil {
			callback = d.completeACPAsk
		}
		prompt := d.acpPrompt(from, fromName, target, proto.FrameAsk, params.CorrelationID, messageID(msg), params.Text, params.Attachments, recall.Text)
		err = decision.Prompt(prompt, func(result ACPPromptResult, promptErr error) {
			var reply, errText *string
			if promptErr != nil {
				text := promptErr.Error()
				errText = &text
			} else {
				text := result.Text
				if text == "" {
					text = fmt.Sprintf("[acp stop_reason=%s, no text]", result.StopReason)
				}
				reply = &text
			}
			d.completeAsHolder(params.CorrelationID, target.PeerID, generation, func() {
				callback(context.Background(), params.CorrelationID, reply, errText)
			})
			d.settleACPAsk(context.Background(), opID, errText)
		})
		if err != nil {
			detail := err.Error()
			d.settleACPAsk(ctx, opID, &detail)
			return AskResult{}, err
		}
		d.markPushed(ctx, msg, pull)
		recall.Shown()
		return AskResult{Transport: "acp", MessageID: messageID(msg)}, nil
	}
	// The open AskTracker row is the queue: Stop surfaces it after the active
	// turn, avoiding tmux input that interrupts Codex and similar runtimes.
	if wsRecipientBusy(target) {
		return AskResult{Transport: "deferred", MessageID: messageID(msg)}, nil
	}

	hookDelivery, err := d.router.SendAsk(
		ctx, SenderOf(from, params.FromPeer), target.PeerID, target.DisplayName, proto.DisplayName(params.ToPeer),
		params.CorrelationID, params.Text, params.ReplyTo, params.Question, params.Attachments, messageID(msg), recall.Text,
	)
	if err != nil {
		// Injection failure at a live pane: do NOT mark unreachable (fail loud,
		// propagate so the route records injection_failed + 503).
		if _, ok := AsDeliveryInjection(err); ok {
			return AskResult{}, err
		}
		if errors.Is(err, ErrNotConnected) || errors.Is(err, ErrTransportUnavailable) {
			d.markTransportUnreachable(ctx, target, "ask", err)
			if params.DeferUnreachable {
				// The open ask waits, and a copy waits in the durable queue,
				// replayed in full (text, attachments, message id) when the
				// recipient reconnects; closing the ask drops it.
				d.queueAsk(ctx, params, from, target, msg, pull)
				return AskResult{Transport: "deferred", MessageID: messageID(msg)}, nil
			}
		}
		return AskResult{}, err
	}

	d.markPushed(ctx, msg, pull)
	recall.Shown()
	return AskResult{Transport: "ws", HookDelivery: hookDelivery, MessageID: messageID(msg)}, nil
}

// receiptFailed reports a hook receipt whose status says nothing was injected.
func receiptFailed(receipt map[string]any) bool {
	status, _ := receipt["status"].(string)
	return status == "failed" || status == "rejected"
}

// frameEnvelope is room for a frame's other fields (ids, names, an ask's
// hint) beside its text, attachments and recall.
const frameEnvelope = 8 << 10

// frameFits refuses, before any record, queue or deferral, a delivery whose
// frame no peer could read (rfcs/text-limits.md rule 3). Only rows stored
// before the message text limit can be this large: an old schedule or job.
// Checking here, not only at the socket, covers an offline recipient (which
// would queue it) and a busy one (which would defer it).
func frameFits(text string, attachments []map[string]any, recall string) error {
	raw, err := json.Marshal(map[string]any{"text": text, "attachments": attachments, "recall": recall})
	if err != nil {
		return err
	}
	if size := len(raw) + frameEnvelope; size > proto.FrameReadLimit {
		return &proto.FrameTooLargeError{Size: size}
	}
	return nil
}

func wsRecipientBusy(peer *proto.Peer) bool {
	if proto.HasCapability(peer.Metadata, proto.CapRuntimeInbox) || proto.HasCapability(peer.Metadata, proto.CapThreadSteering) {
		return false
	}
	return peer.Status == proto.StatusBusy || peer.TurnState == proto.TurnWorking
}

func peerIDString(value *proto.PeerID) string {
	if value == nil {
		return ""
	}
	return string(*value)
}
func stringValuePeer(value *proto.Peer) string {
	if value == nil {
		return ""
	}
	return string(value.PeerID)
}

// completeAsHolder runs a runtime's completion of ask cid under the ask's
// Claim, once any reply or hand-off holding it is done, and only if holder
// still holds it then. A completion from a peer the ask was delegated away
// from is dropped: the new holder answers. One from a peer a failed hand-off
// returned the ask to lands.
func (d *PeerDelivery) completeAsHolder(cid string, holder proto.PeerID, generation int, complete func()) {
	if d.asks == nil {
		complete()
		return
	}
	d.asks.RunClaimed(cid, func(ask *Ask) {
		if ask.ToPeerID != holder || ask.Generation != generation {
			log.Printf("delivery: completion of ask %s from %s (assignment %d) dropped: the ask is with %s (assignment %d)", cid, holder, generation, ask.ToPeerID, ask.Generation)
			return
		}
		complete()
	})
}

func (d *PeerDelivery) completeACPAsk(ctx context.Context, cid string, reply, errText *string) {
	d.completeRuntimeAsk(ctx, cid, reply, errText, "ACP error: ")
}

// completeRuntimeAsk closes an ask a runtime answered on the daemon's side
// (ACP): it notifies the asker with the framed reply, or stashes it when the
// asker cannot take it now.
func (d *PeerDelivery) completeRuntimeAsk(ctx context.Context, cid string, reply, errText *string, errPrefix string) {
	if d.asks == nil {
		return
	}
	ask, ok := d.asks.Get(cid)
	if !ok || ask.Closed {
		return
	}
	isError := errText != nil
	body := ""
	if reply != nil {
		body = *reply
	}
	if isError {
		body = errPrefix + *errText
	}
	reason := "ack_with_msg"
	if isError {
		reason = "send_failed"
	}
	framed := ask.ReplyFrame("ack") + " " + body
	// A pull asker (relay MCP, jobs, a waiter) retrieves the reply from the
	// ask itself, exactly as an ack would leave it; it has no socket to push
	// to. A waiter that left before the close handed the ask back to push.
	if ask.ReplyDelivery == "pull" {
		closed, ok := d.asks.Resolve(ctx, cid, reason, &body, nil)
		delivered := !isError
		if ok && closed.ReplyDelivery != "pull" {
			delivered = d.PushClosedReply(ctx, closed, string(closed.ToPeerID), framed, body, nil) && !isError
		}
		d.reportClosed(ctx, closed, ok, reason, body, delivered)
		return
	}
	result, err := d.Notify(ctx, NotifyParams{FromPeer: string(ask.ToPeerID), ToPeer: string(ask.FromPeerID), Text: framed, BypassCircle: true, CorrelationID: cid, ThreadText: body})
	delivered := err == nil && result.Delivered()
	if !delivered && !isError && !(err == nil && result.Queued()) {
		var identity *AskerIdentity
		if asker, found := d.reg.GetPeer(ask.FromPeerID); found && asker.Machine != "" && asker.Machine != "unknown" && asker.Path != "" {
			identity = &AskerIdentity{DisplayName: asker.DisplayName, Circle: asker.Circle, Backend: asker.Backend, Path: asker.Path, Machine: asker.Machine}
		}
		d.asks.SetPendingReply(ctx, cid, framed, identity, false)
		return
	}
	if !isError && reply != nil {
		d.asks.CaptureReply(ctx, cid, *reply, nil)
	}
	closed, ok := d.asks.Close(ctx, cid, reason)
	d.reportClosed(ctx, closed, ok, reason, body, delivered)
}

// RecordReply stores an ask's reply as an unread reply message to the asker
// (#690), as a pushed reply is stored by its delivery, without pushing it: a
// pull asker's waiter returns the reply, and an asker that stopped waiting
// reads it with read_message or list_messages. text is the reply body.
func (d *PeerDelivery) RecordReply(ctx context.Context, ask *Ask, sender, text string, attachments []map[string]any) bool {
	// A remote asker's reply is recorded by its own machine, when the
	// result settles there: no local peer reads it here.
	if d.messages == nil || ask == nil || ask.FromPeerID == "" || proto.IsRemotePeerID(ask.FromPeerID) {
		return false
	}
	// A sender that is not a peer (the operator) is named, with no id, as
	// a pushed notice names it.
	fromID, fromName := "", sender
	if sender == string(ask.ToPeerID) {
		fromID, fromName = sender, string(ask.ToPeerName)
	} else if p, ok := d.reg.GetPeer(proto.PeerID(sender)); ok && p != nil {
		fromID, fromName = string(p.PeerID), string(p.DisplayName)
	}
	return d.messages.Record(ctx, state.PeerMessage{
		Kind: state.MessageReply, PeerID: string(ask.FromPeerID), PeerName: string(ask.FromPeerName),
		FromPeerID: fromID, FromName: fromName, CorrelationID: ask.CorrelationID,
		TraceID: ask.CorrelationID, Text: text, Attachments: attachments,
	}) != nil
}

// closedReplyKeepTimeout bounds the write that keeps a reply PushClosedReply
// could not push. It runs past the request's own cancellation: the ask is
// already closed, so this write is the reply's last home.
const closedReplyKeepTimeout = 5 * time.Second

// PushClosedReply sends the reply to an ask that is already closed, for an
// asker whose waiter left before the close (#719). The ask cannot be reopened
// for a retry, so a send that fails is kept as RecordReply keeps a pulled
// reply: durable and unread, never lost. Reports whether it was delivered.
func (d *PeerDelivery) PushClosedReply(ctx context.Context, ask *Ask, sender, framed, body string, attachments []map[string]any) bool {
	res, err := d.Notify(ctx, NotifyParams{
		FromPeer: sender, ToPeer: string(ask.FromPeerID), Text: framed,
		BypassCircle: true, Attachments: attachments,
		CorrelationID: ask.CorrelationID, ThreadText: body,
	})
	if err != nil {
		keepCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closedReplyKeepTimeout)
		defer cancel()
		if d.RecordReply(keepCtx, ask, sender, body, attachments) {
			log.Printf("delivery: reply to ask %s could not be pushed (%v); kept as an unread message", ask.CorrelationID, err)
		} else {
			log.Printf("delivery: reply to ask %s could not be pushed (%v) and could not be kept", ask.CorrelationID, err)
		}
		return false
	}
	return res.Delivered()
}

// reportClosed hands a close this delivery made to the installed recorder.
func (d *PeerDelivery) reportClosed(ctx context.Context, ask *Ask, closed bool, reason, reply string, delivered bool) {
	if closed && d.askClosed != nil {
		d.askClosed(ctx, ask, reason, reply, delivered)
	}
}

// OpenScheduledAsk registers and delivers a scheduled ask, rolling back the
// AskTracker entry on send failure. Job dispatch passes replyDelivery="pull":
// the @jobs sender has no transport, so the executor's ack reply is retained on
// the ask instead of attempting a notify back to a peer that cannot receive it.
func (d *PeerDelivery) OpenScheduledAsk(ctx context.Context, fromPeer, toPeer, text string, circle *string, replyDelivery string) (string, error) {
	if d.asks == nil {
		return "", errors.New("delivery: AskTracker is required to open scheduled asks")
	}
	// A schedule names its ends by peer_id when it could resolve them; the
	// ask records the peer's current name beside it.
	identity := func(s string) (proto.PeerID, proto.DisplayName) {
		if p, ok := d.reg.GetPeer(proto.PeerID(s)); ok {
			return p.PeerID, p.DisplayName
		}
		return proto.PeerID(s), proto.DisplayName(s)
	}
	fromID, fromName := identity(fromPeer)
	toID, toName := identity(toPeer)
	cid, err := d.asks.Register(ctx, RegisterAskParams{
		FromPeerID:    fromID,
		FromPeerName:  fromName,
		ToPeerID:      toID,
		ToPeerName:    toName,
		Text:          text,
		ReplyDelivery: replyDelivery,
	})
	if err != nil {
		return "", err
	}
	// The human's scheduled ask waits for an offline agent, as every other
	// send from the human does (#762 item 2).
	fromHuman := false
	if d.router != nil && d.router.human != nil {
		// The sender as a send resolves it: a peer id, a name, or a surface
		// alias for the human ("dashboard", "telegram").
		if human, _ := d.router.human.Human(); human != "" {
			from, _, _ := d.reg.CheckAccess(ctx, fromPeer, fromPeer, true, nil)
			fromHuman = fromID == human || (from != nil && from.PeerID == human)
		}
	}
	if _, err := d.DeliverAsk(ctx, DeliverAskParams{
		FromPeer:         fromPeer,
		ToPeer:           toPeer,
		Text:             text,
		CorrelationID:    cid,
		Circle:           circle,
		Scheduled:        true,
		DeferUnreachable: fromHuman,
	}); err != nil {
		_, _ = d.asks.Close(ctx, cid, "send_failed")
		return "", err
	}
	return cid, nil
}

// ----------------------------------------------------------------------------
// Broadcast
// ----------------------------------------------------------------------------

// Broadcast fans out best-effort to all eligible connected peers (circle-gated
// unless the sender bypasses), deferring pending_first_turn WS peers behind the
// seed gate and (when ACPRoute is live) routing ACP peers separately. Returns
// the delivered display-names and per-recipient failures. Mirrors
// PeerDeliveryService.broadcast.
func (d *PeerDelivery) Broadcast(ctx context.Context, fromPeer, text string, exclude []string, bypassCircle bool) (sent []proto.DisplayName, failed []BroadcastFailure) {
	excludeNames := map[string]struct{}{fromPeer: {}}
	for _, n := range exclude {
		excludeNames[n] = struct{}{}
	}

	excludeIDs := map[proto.PeerID]struct{}{}
	// Resolve the sender to learn its circle / bypass status. bypass_circle here
	// so an unknown/cross-circle sender lookup never errors the broadcast.
	fromObj, _, _ := d.reg.CheckAccess(ctx, fromPeer, fromPeer, true, nil)
	sender := SenderOf(fromObj, fromPeer)

	peers := d.reg.GetAllPeers()
	idToName := map[proto.PeerID]proto.DisplayName{}
	for _, p := range peers {
		idToName[p.PeerID] = p.DisplayName
		if _, ex := excludeNames[string(p.DisplayName)]; ex {
			excludeIDs[p.PeerID] = struct{}{}
		}
		if _, ex := excludeNames[string(p.PeerID)]; ex {
			excludeIDs[p.PeerID] = struct{}{}
		}
	}

	senderBypasses := fromObj != nil && (bypassCircle || fromObj.Role.BypassesCircles())
	if fromObj != nil && !senderBypasses {
		for _, p := range peers {
			if p.Circle != fromObj.Circle && !p.Role.BypassesCircles() {
				excludeIDs[p.PeerID] = struct{}{}
			}
		}
	}
	// A broadcast is inbound work for each recipient: peers that cannot take
	// direct input are skipped rather than counted as failures.
	for _, p := range peers {
		if proto.RequireAddressable(fromObj, p) != nil {
			excludeIDs[p.PeerID] = struct{}{}
		}
	}
	// With an inbox, the human and the surfaces that render it never take a
	// broadcast frame directly; the inbox decides (opt-in, default off).
	if d.inbox != nil {
		for _, p := range peers {
			if d.inbox.Owns(p) || proto.IsInboxSurface(p) {
				excludeIDs[p.PeerID] = struct{}{}
			}
		}
		if name, ok := d.broadcastToInbox(ctx, fromObj, fromPeer, text, excludeNames); ok {
			sent = append(sent, name)
		}
	}

	var fromIDPtr *string
	if fromObj != nil {
		s := string(fromObj.PeerID)
		fromIDPtr = &s
	}
	broadcastID := d.reg.AddEvent(ctx, "broadcast", map[string]any{
		"from":         fromPeer,
		"text":         text,
		"exclude":      exclude,
		"from_peer_id": fromIDPtr,
	})

	// Each agent recipient gets its own record, so a broadcast has a
	// message_id like any other message and a pull recipient is nudged.
	byID := map[proto.PeerID]*proto.Peer{}
	for _, p := range peers {
		byID[p.PeerID] = p
	}
	record := func(id proto.PeerID) *state.PeerMessage {
		p := byID[id]
		if p == nil {
			return nil
		}
		return d.messages.Record(ctx, state.PeerMessage{
			Kind: state.MessageBroadcast, PeerID: string(id), PeerName: string(p.DisplayName),
			FromPeerID: stringValuePeer(fromObj), FromName: string(sender.Name), Text: text,
			TraceID: broadcastID, // ties every copy to the one broadcast and its journal row
		})
	}

	// ACP-routed recipients have no WS session, so route them separately before
	// the WebSocket fanout. Broadcast replies are intentionally discarded.
	for _, p := range peers {
		if _, ex := excludeIDs[p.PeerID]; ex {
			continue
		}
		if p.Status == proto.StatusOffline {
			continue
		}
		if decision, ok := d.transport.ACPRoute(p); ok && decision != nil {
			excludeIDs[p.PeerID] = struct{}{}
			msg := record(p.PeerID)
			prompt := d.acpPrompt(fromObj, sender.Name, p, proto.FrameBroadcast, "", messageID(msg), text, nil, "")
			if err := decision.Prompt(prompt, func(_ ACPPromptResult, err error) {
				if err != nil {
					log.Printf("delivery: ACP broadcast to %s failed: %v", p.PeerID, err)
				}
			}); err != nil {
				d.messages.Discard(ctx, msg)
				failed = append(failed, BroadcastFailure{PeerID: p.PeerID, Error: err.Error()})
			} else {
				d.messages.MarkRead(ctx, msg) // an ACP session is always pushed
				sent = append(sent, p.DisplayName)
			}
		}
	}

	// WS recipients still seeding (pending_first_turn) would have the broadcast
	// interleaved with their in-flight spawn seed: deliver each via a background
	// goroutine that awaits the seed gate first. One pending peer never blocks
	// the rest of the fanout.
	var deferredNames []proto.DisplayName
	for _, p := range peers {
		if _, ex := excludeIDs[p.PeerID]; ex {
			continue
		}
		if p.Status == proto.StatusOffline {
			continue
		}
		if p.TurnState != proto.TurnPendingFirstTurn {
			continue
		}
		excludeIDs[p.PeerID] = struct{}{}
		d.deferBroadcastUntilSeedSettled(ctx, sender, text, p, record(p.PeerID))
		deferredNames = append(deferredNames, p.DisplayName)
	}

	var (
		recordsMu sync.Mutex
		records   = map[proto.PeerID]*state.PeerMessage{}
		pulled    = map[proto.PeerID]bool{}
	)
	sentIDs, failures := d.router.Broadcast(ctx, sender, excludeIDs, func(id proto.PeerID) BroadcastBody {
		msg := record(id)
		body, pull := wireText(msg, text, d.MessageMode(ctx, byID[id]) == MessageDeliveryPull)
		recordsMu.Lock()
		records[id], pulled[id] = msg, pull
		recordsMu.Unlock()
		return BroadcastBody{Text: body, MessageID: messageID(msg)}
	})
	for _, id := range sentIDs {
		d.markPushed(ctx, records[id], pulled[id])
		if name, ok := idToName[id]; ok {
			sent = append(sent, name)
		}
	}
	for _, f := range failures {
		d.messages.Discard(ctx, records[f.PeerID])
	}
	sent = append(sent, deferredNames...)
	return sent, append(failed, failures...)
}

// broadcastToInbox stores a broadcast for the human when human.broadcast is on
// and the human was neither the sender nor excluded. ok reports a stored item.
func (d *PeerDelivery) broadcastToInbox(ctx context.Context, from *proto.Peer, fromPeer, text string, exclude map[string]struct{}) (proto.DisplayName, bool) {
	human, name := d.inbox.Human()
	if human == "" || !d.inbox.cfg.Broadcast || (from != nil && from.PeerID == human) {
		return "", false
	}
	if _, skip := exclude[string(human)]; skip {
		return "", false
	}
	if _, skip := exclude[string(name)]; skip {
		return "", false
	}
	fromName := fromPeer
	if from != nil {
		fromName = string(from.DisplayName)
	}
	if _, err := d.inbox.Store(ctx, InboxStoreParams{
		Kind: InboxBroadcast, TraceKind: "broadcast",
		FromPeerID: stringValuePeer(from), FromName: fromName, Text: text,
	}); err != nil {
		log.Printf("delivery: broadcast to inbox failed: %v", err)
		return "", false
	}
	return name, true
}

// ----------------------------------------------------------------------------
// Seed gate + transport-unreachable helpers
// ----------------------------------------------------------------------------

// gateOnSeedSettled holds a WS pane injection while target's spawn seed is in
// flight (target is pending_first_turn). Only WS-routed targets inject into a
// pane — ACP-routed targets prompt the broker (which serializes turns itself) —
// so this is a no-op for ACP. Bounded wait; proceeds anyway on timeout rather
// than re-queueing (there is no flush trigger to re-arm a live delivery).
func (d *PeerDelivery) gateOnSeedSettled(ctx context.Context, target *proto.Peer) {
	if target == nil || target.TurnState != proto.TurnPendingFirstTurn {
		return
	}
	if decision, ok := d.transport.ACPRoute(target); ok && decision != nil {
		return
	}
	d.awaitSeedSettled(ctx, target.PeerID)
}

// awaitSeedSettled polls the registry until the peer leaves pending_first_turn,
// the peer vanishes, the bounded deadline elapses, or ctx is cancelled. Mirrors
// seed_gate.await_seed_settled.
func (d *PeerDelivery) awaitSeedSettled(ctx context.Context, id proto.PeerID) {
	deadline := time.Now().Add(seedSettleWait)
	for {
		p, ok := d.reg.GetPeer(id)
		if !ok || p.TurnState != proto.TurnPendingFirstTurn {
			return
		}
		if time.Now().After(deadline) {
			log.Printf("delivery: %s proceeding while still pending_first_turn (seed not settled within %s)", id, seedSettleWait)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-d.closeCh:
			return
		case <-time.After(seedSettlePoll):
		}
	}
}

// deferBroadcastUntilSeedSettled schedules a single broadcast to a still-seeding
// WS peer in a background goroutine, tracked so Close can join it. The peer is
// already connected, so the queued-delivery store (which only flushes on ws
// connect) would strand the message — instead we wait out the seed gate and
// send directly. One pending peer must never block the rest of the broadcast
// fanout. No-op after Close (mirrors peer.Registry.spawnTracked's gate).
func (d *PeerDelivery) deferBroadcastUntilSeedSettled(ctx context.Context, from Sender, text string, target *proto.Peer, msg *state.PeerMessage) {
	d.closeMu.Lock()
	if d.closed {
		d.closeMu.Unlock()
		d.messages.Discard(ctx, msg)
		return
	}
	d.wg.Add(1)
	d.closeMu.Unlock()
	go func() {
		defer d.wg.Done()
		ctx := context.Background()
		d.awaitSeedSettled(ctx, target.PeerID)
		body, pull := wireText(msg, text, d.MessageMode(ctx, target) == MessageDeliveryPull)
		if err := d.router.BroadcastToSession(ctx, from, BroadcastBody{Text: body, MessageID: messageID(msg)}, target.PeerID); err != nil {
			d.messages.Discard(ctx, msg)
			log.Printf("delivery: deferred broadcast to %s failed after seed gate: %v", target.PeerID, err)
			return
		}
		d.markPushed(ctx, msg, pull)
	}()
}

// Close unblocks any goroutine parked in awaitSeedSettled's seed-gate poll
// (up to seedSettleWait=25s) and joins them. Call before the registry/store
// shut down — a deferred broadcast that outlives them would read/write closed
// state.
func (d *PeerDelivery) Close() {
	d.closeMu.Lock()
	if !d.closed {
		d.closed = true
		close(d.closeCh)
	}
	d.closeMu.Unlock()
	d.wg.Wait()
}

// markTransportUnreachable drives a transport-owned peer offline after a genuine
// TransportError. Pane-backed runtimes can outlive a disconnected sidecar, so
// lazy repair owns their runtime-evidence check before changing lifecycle state.
func (d *PeerDelivery) markTransportUnreachable(ctx context.Context, target *proto.Peer, operation string, transportErr error) {
	if target == nil {
		return
	}
	if target.PaneID != nil && *target.PaneID != "" {
		return
	}
	if target.Metadata != nil {
		if v, ok := target.Metadata["repowire_cli_fallback"].(bool); ok && v {
			return
		}
	}
	if _, err := d.reg.MarkOffline(ctx, target.PeerID, false); err != nil {
		log.Printf("delivery: mark %s offline after %s transport failure failed: %v", target.PeerID, operation, err)
		return
	}
	log.Printf("delivery: marked peer %s offline after %s transport failure: %v", target.PeerID, operation, transportErr)
}

// humanSurface names the surface a message from the human came through: the
// one the sender named (an ask's origin), else the surface alias it was sent
// as (HumanSurfaceAlias, the rule the ask route's inbox item uses too).
// Empty for any other sender, and when the human sent as itself. Stored as
// given; readers map the names.
func (d *PeerDelivery) humanSurface(from *proto.Peer, raw, named string) string {
	if d.inbox == nil || from == nil {
		return ""
	}
	human, _ := d.inbox.Human()
	if human == "" || from.PeerID != human {
		return ""
	}
	if named != "" {
		return named
	}
	return HumanSurfaceAlias(raw)
}

// HumanSurfaceAlias is the surface a sender address names when it is one of
// the human's doors ("dashboard", "telegram", "slack"), else "".
func HumanSurfaceAlias(raw string) string {
	switch raw {
	case "dashboard", "telegram", "slack":
		return raw
	}
	return ""
}
