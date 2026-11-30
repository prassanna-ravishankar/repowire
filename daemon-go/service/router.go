package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

// ----------------------------------------------------------------------------
// Transport seam.
//
// *WebSocketTransport (transport.go) implements this narrower interface plus the
// full wire primitives. The router (and, one layer up, PeerDelivery) depend only
// on Transport so they stay testable. ACPRoute is the only ACP-aware method;
// transport choice remains above the wire-level router.
// ----------------------------------------------------------------------------

// Transport is the narrow seam the router/delivery layer routes against. The
// concrete *WebSocketTransport satisfies it; tests fake it.
type Transport interface {
	Send(ctx context.Context, id proto.PeerID, v any) error
	SendAndWaitDeliveryAck(ctx context.Context, id proto.PeerID, v any, timeout time.Duration) (map[string]any, error)
	IsConnected(id proto.PeerID) bool
	GetAllSessions() []proto.PeerID
	ConnectionPaneID(id proto.PeerID) (string, bool)
	Ping(ctx context.Context, id proto.PeerID, timeout time.Duration) (map[string]any, error)
	ACPRoute(target *proto.Peer) (decision *ACPRouteDecision, ok bool)
}

var _ Transport = (*WebSocketTransport)(nil)

// ACPRouteDecision is a validated ACP routing decision for one peer.
type ACPRouteDecision struct {
	PeerID  proto.PeerID
	Spec    ACPPeerSpec
	manager *ACPManager
}

// Prompt schedules a persistent ACP session/prompt turn. Completion runs on a
// broker goroutine; accepting the prompt is intentionally non-blocking.
func (d *ACPRouteDecision) Prompt(text string, complete func(ACPPromptResult, error)) error {
	if d == nil || d.manager == nil {
		return errors.New("ACP route has no manager")
	}
	return d.manager.Prompt(d.Spec, text, complete)
}

// ----------------------------------------------------------------------------
// DeliveryInjectionError — the typed fail-loud rejection.
//
// The ws-hook was reached but injection failed/was rejected at the pane. The
// connection is alive, so the peer must NOT be marked unreachable — the route
// records injection_failed and returns 503. Mirrors Python
// DeliveryInjectionError (a TransportError subclass carrying the hook receipt).
// ----------------------------------------------------------------------------

// DeliveryInjectionError is raised when a delivery_ack reports a terminal
// failed/rejected injection. It is distinct from ErrNotConnected (no live
// socket → no_connection trace), which is the plain-TransportError analogue.
type DeliveryInjectionError struct {
	Status       string         // "failed" | "rejected"
	Detail       string         // hook-supplied detail (falls back to Status)
	HookDelivery map[string]any // the terminal delivery_ack frame
}

func (e *DeliveryInjectionError) Error() string {
	return "ask injection " + e.Status + ": " + e.Detail
}

// AsDeliveryInjection unwraps err to a *DeliveryInjectionError if it is one.
func AsDeliveryInjection(err error) (*DeliveryInjectionError, bool) {
	var d *DeliveryInjectionError
	return d, errors.As(err, &d)
}

// ----------------------------------------------------------------------------
// MessageRouter — wire-level send + the blocking query future.
//
// The router speaks ONLY WS; transport CHOICE (ACP-before-WS) lives one layer up
// in PeerDelivery via Transport.ACPRoute. It is given the Transport seam (not the
// concrete *WebSocketTransport) so tests can fake it.
// ----------------------------------------------------------------------------

// MessageRouter turns a routing intent (send query/ask/notify to a PeerID) into
// a wire frame on the transport, and — for the blocking query path — waits on
// the QueryTracker future. Every routing function takes proto.PeerID as the
// target; passing a DisplayName is a compile error, which is the whole point.
type MessageRouter struct {
	transport Transport
	reg       *peer.Registry
	// human, when set, names the human peer so frames it sends carry
	// from_role="human". Renderers frame those as the user's instructions
	// whatever the human peer is called.
	human interface {
		Human() (proto.PeerID, proto.DisplayName)
	}
}

// Sender is a frame's resolved sender. Name goes on the wire as from_peer; ID
// alone decides from_role, because display names are unique only per circle.
type Sender struct {
	ID   proto.PeerID
	Name proto.DisplayName
}

// SenderOf returns the canonical sender for a resolved peer, or the raw
// identifier when the sender is not registered.
func SenderOf(p *proto.Peer, raw string) Sender {
	if p == nil {
		return Sender{Name: proto.DisplayName(raw)}
	}
	return Sender{ID: p.PeerID, Name: p.DisplayName}
}

// stampSender writes from_peer and marks a frame sent by the human peer.
func (m *MessageRouter) stampSender(frame map[string]any, from Sender) map[string]any {
	frame["from_peer"] = string(from.Name)
	if m.human == nil || from.ID == "" {
		return frame
	}
	if id, _ := m.human.Human(); id == from.ID {
		frame["from_role"] = string(proto.RoleHuman)
	}
	return frame
}

// NewMessageRouter wires the router to the transport, tracker, and registry. The
// transport is taken by interface so the real *WebSocketTransport and a test
// fake are both accepted.
func NewMessageRouter(transport Transport, reg *peer.Registry) *MessageRouter {
	return &MessageRouter{transport: transport, reg: reg}
}

// SendNotification puts a fire-and-forget notify frame on the wire and waits up
// to deliveryAckTimeout for an optional hook receipt. Wire shape:
// {type:notify, delivery_id, from_peer, to_peer, text, attachments?, recall?}.
// recall is orchestrator delivery context, rendered after the body. Returns the
// hook_delivery map (nil when the hook didn't ack). deliveryID, when "", is
// minted as "notif-delivery-<hex8>". messageID, when set, names the recipient's
// message record (frame field message_id). A missing ack is not an error (older
// hooks never ack). Mirrors MessageRouter.send_notification.
func (m *MessageRouter) SendNotification(
	ctx context.Context,
	from Sender,
	to proto.PeerID,
	toName proto.DisplayName,
	intendedRecipientName proto.DisplayName,
	text string,
	attachments []map[string]any,
	deliveryID string,
	messageID string,
	recall string,
) (hookDelivery map[string]any, err error) {
	if deliveryID == "" {
		deliveryID = NewNotifyDeliveryID()
	}
	frame := map[string]any{
		"type":        string(proto.FrameNotify),
		"delivery_id": deliveryID,
		"to_peer":     string(toName),
		"text":        text,
	}
	if len(attachments) > 0 {
		frame["attachments"] = attachments
	}
	if messageID != "" {
		frame["message_id"] = messageID
	}
	if recall != "" {
		frame["recall"] = recall
	}
	m.stampSender(frame, from)
	m.logDeliveryTrace("Notify", from.Name, intendedRecipientName, toName, to)
	return m.transport.SendAndWaitDeliveryAck(ctx, to, frame, deliveryAckTimeout)
}

// SendAsk puts a first-class ask frame on the wire and waits for the optional
// hook receipt. Wire shape: {type:ask, delivery_id, correlation_id, from_peer,
// to_peer, text(+close-hint), reply_to?, question?, attachments?, message_id?,
// recall?}. A delivery_ack with status in {"failed","rejected"} is raised as a *DeliveryInjectionError
// (FAIL LOUD); any other ack is returned as hookDelivery. The daemon does NOT
// track pickup — open asks resurface via /asks/pending until acked. Mirrors
// MessageRouter.send_ask.
func (m *MessageRouter) SendAsk(
	ctx context.Context,
	from Sender,
	to proto.PeerID,
	toName proto.DisplayName,
	intendedRecipientName proto.DisplayName,
	correlationID string,
	text string,
	replyTo *string,
	question map[string]any,
	attachments []map[string]any,
	messageID string,
	recall string,
) (hookDelivery map[string]any, err error) {
	var hint string
	if question != nil {
		hint = fmt.Sprintf(`↳ answer("%s", option_id=...) or answer("%s", text="...")`, correlationID, correlationID)
	} else {
		hint = fmt.Sprintf(`↳ ack("%s"), ack("%s", "reply"), or decline("%s", "reason")`, correlationID, correlationID, correlationID)
	}
	hintedText := strings.TrimRight(text, " \t\r\n") + "\n" + hint

	frame := map[string]any{
		"type":           string(proto.FrameAsk),
		"delivery_id":    "ask-delivery-" + uuid.NewString()[:8],
		"correlation_id": correlationID,
		"to_peer":        string(toName),
		"text":           hintedText,
	}
	if len(attachments) > 0 {
		frame["attachments"] = attachments
	}
	if replyTo != nil {
		frame["reply_to"] = *replyTo
	}
	if question != nil {
		frame["question"] = question
	}
	if messageID != "" {
		frame["message_id"] = messageID
	}
	if recall != "" {
		frame["recall"] = recall
	}
	m.stampSender(frame, from)
	m.logDeliveryTrace("Ask", from.Name, intendedRecipientName, toName, to)

	ack, err := m.transport.SendAndWaitDeliveryAck(ctx, to, frame, deliveryAckTimeout)
	if err != nil {
		return nil, err
	}
	if ack != nil {
		if status, _ := ack["status"].(string); status == "failed" || status == "rejected" {
			detail, _ := ack["detail"].(string)
			if detail == "" {
				detail = status
			}
			// FAIL LOUD: the hook was reached but injection failed/was rejected.
			// The socket is alive — the caller must NOT mark the peer unreachable.
			return nil, &DeliveryInjectionError{Status: status, Detail: detail, HookDelivery: ack}
		}
	}
	return ack, nil
}

// BroadcastBody is what one recipient of a broadcast is sent: the text (the
// body, or a pull recipient's nudge) and the message_id its record carries
// ("" when unrecorded).
type BroadcastBody struct {
	Text      string
	MessageID string
}

// broadcastFrame is one recipient's broadcast envelope.
func (m *MessageRouter) broadcastFrame(from Sender, body BroadcastBody) map[string]any {
	frame := map[string]any{
		"type": string(proto.FrameBroadcast),
		"text": body.Text,
	}
	if body.MessageID != "" {
		frame["message_id"] = body.MessageID
	}
	return m.stampSender(frame, from)
}

// BroadcastToSession sends one broadcast envelope to a single live WS session.
// Used for deferred broadcast to a peer that was pending_first_turn at fanout.
// Returns ErrNotConnected when the session has no live transport.
func (m *MessageRouter) BroadcastToSession(ctx context.Context, from Sender, body BroadcastBody, to proto.PeerID) error {
	return m.transport.Send(ctx, to, m.broadcastFrame(from, body))
}

// Broadcast fans out to every connected peer minus exclude (a set of PeerID),
// best-effort, each recipient getting its own frame from bodyFor. Returns the
// sent peer_ids and per-recipient failures; one failure never aborts the
// fanout. bodyFor runs concurrently, once per recipient.
func (m *MessageRouter) Broadcast(
	ctx context.Context,
	from Sender,
	exclude map[proto.PeerID]struct{},
	bodyFor func(proto.PeerID) BroadcastBody,
) (sent []proto.PeerID, failed []BroadcastFailure) {
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for _, id := range m.transport.GetAllSessions() {
		if _, skip := exclude[id]; skip {
			continue
		}
		wg.Add(1)
		go func(id proto.PeerID) {
			defer wg.Done()
			if err := m.transport.Send(ctx, id, m.broadcastFrame(from, bodyFor(id))); err != nil {
				mu.Lock()
				failed = append(failed, BroadcastFailure{PeerID: id, Error: err.Error()})
				mu.Unlock()
				return
			}
			mu.Lock()
			sent = append(sent, id)
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return sent, failed
}

// BroadcastFailure is one recipient whose transport raised.
type BroadcastFailure struct {
	PeerID proto.PeerID
	Error  string
}

// logDeliveryTrace emits the same structured delivery-trace log line the Python
// router logs before send (sender identity, intended recipient, resolved
// peer_id, frame.to_peer, actual delivered pane_id). Truthfulness only: it
// records what we resolved, never claims an injection that didn't happen.
func (m *MessageRouter) logDeliveryTrace(kind string, from, intendedRecipient, toName proto.DisplayName, to proto.PeerID) {
	intended := intendedRecipient
	if intended == "" {
		intended = toName
	}
	pane, _ := m.transport.ConnectionPaneID(to)
	log.Printf(
		"%s delivery trace: sender_identity=%s intended_recipient_name=%s resolved_peer_id=%s frame.to_peer=%s actual_delivered_pane_id=%s",
		kind, from, intended, to, toName, pane,
	)
}
