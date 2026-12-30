package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// ============================================================================
// Messages: the durable record behind every message an agent peer receives
// (rfcs/message-ids-pull-delegate.md). PeerDelivery records a notify, an ask,
// or an ask reply here before choosing a transport, so the frame can carry a
// message_id the recipient can later list, peek at, or fetch.
//
// A recipient that chose pull delivery is sent a one-line nudge naming the
// id instead of the body. The choice is durable per peer_id. Records expire
// under the retention policy (service/retention.go).
// ============================================================================

// Message delivery modes.
const (
	MessageDeliveryPush = "push"
	MessageDeliveryPull = "pull"
)

const (
	nudgePreviewRunes = 80
	// discardTimeout bounds deleting a failed send's record.
	discardTimeout = 5 * time.Second
)

// MessageStore is the persistence seam; *state.Store satisfies it.
type MessageStore interface {
	InsertPeerMessage(ctx context.Context, msg *state.PeerMessage) error
	PeerMessage(ctx context.Context, id string) (*state.PeerMessage, error)
	PeerMessagesByID(ctx context.Context, ids []string) (map[string]*state.PeerMessage, error)
	AskMessageID(ctx context.Context, peerID, cid string) (string, error)
	ListPeerMessages(ctx context.Context, filter state.PeerMessageFilter) ([]state.PeerMessage, error)
	MarkPeerMessageRead(ctx context.Context, id string) (bool, error)
	DeletePeerMessage(ctx context.Context, id string) error
	SetPeerMessageDelivery(ctx context.Context, peerID, mode string) error
	PeerMessageDeliveries(ctx context.Context) (map[string]string, error)
}

// Messages records and serves agent peer messages.
type Messages struct {
	store       MessageStore
	defaultMode string // a peer's mode until it chooses one; push unless configured

	mu    sync.Mutex
	modes map[proto.PeerID]string // loaded on first use; guarded by mu

	// recorded are told of each recorded message (OnRecord); guarded by
	// recordedMu, since a hook can be added while messages already flow.
	recordedMu sync.RWMutex
	recorded   []func(state.PeerMessage)
	read       []func(state.PeerMessage)
}

// OnRecord calls f with each message once it is recorded; f must hand the
// message to its own worker.
func (m *Messages) OnRecord(f func(state.PeerMessage)) {
	m.recordedMu.Lock()
	m.recorded = append(m.recorded, f)
	m.recordedMu.Unlock()
}

// OnRead calls f with each message the first time it is marked read (its
// body reached its recipient); f must hand the message to its own worker.
func (m *Messages) OnRead(f func(state.PeerMessage)) {
	m.recordedMu.Lock()
	m.read = append(m.read, f)
	m.recordedMu.Unlock()
}

// NewMessages wires the message record over store.
func NewMessages(store MessageStore) *Messages {
	return &Messages{store: store, defaultMode: MessageDeliveryPush}
}

// WithDefaultMode sets the mode of every peer that has not chosen one
// (daemon.message_delivery). An unknown mode leaves push.
func (m *Messages) WithDefaultMode(mode string) *Messages {
	if ValidMessageDelivery(mode) {
		m.defaultMode = mode
	}
	return m
}

// ValidMessageDelivery reports whether mode is push or pull.
func ValidMessageDelivery(mode string) bool {
	return mode == MessageDeliveryPush || mode == MessageDeliveryPull
}

// NewNotifyDeliveryID mints a notify's delivery id, which is also its trace
// id. Delivery ids carry a whole UUID: a receiver skips a delivery_id it has
// already injected (#1366), so two deliveries must never share one.
func NewNotifyDeliveryID() string { return "notif-delivery-" + uuid.NewString() }

// NewAskDeliveryID mints an ask frame's delivery id (see NewNotifyDeliveryID).
func NewAskDeliveryID() string { return "ask-delivery-" + uuid.NewString() }

// Mode is p's delivery mode: the one p chose, else the daemon default for a
// peer that can follow a nudge (an agent or orchestrator calls read).
// A peer that cannot, such as a service bridge, is pushed unless it chose
// pull itself.
func (m *Messages) Mode(ctx context.Context, p *proto.Peer) string {
	if m == nil || p == nil {
		return MessageDeliveryPush
	}
	fallback := MessageDeliveryPush
	if canPull(p.Role) {
		fallback = m.defaultMode
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadModesLocked(ctx); err != nil {
		log.Printf("messages: load delivery modes: %v", err)
		return fallback
	}
	if mode := m.modes[p.PeerID]; ValidMessageDelivery(mode) {
		return mode
	}
	return fallback
}

// canPull reports whether a peer of role reads its own messages by id. An
// unset role is a pre-role agent.
func canPull(role proto.PeerRole) bool {
	return role == "" || role == proto.RoleAgent || role == proto.RoleOrchestrator
}

// SetMode records id's delivery mode, push or pull. The write and the cache
// change together under the lock, so concurrent calls cannot leave the cache
// disagreeing with the store.
func (m *Messages) SetMode(ctx context.Context, id proto.PeerID, mode string) error {
	if !ValidMessageDelivery(mode) {
		return fmt.Errorf("message delivery must be %s or %s", MessageDeliveryPush, MessageDeliveryPull)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadModesLocked(ctx); err != nil {
		return err
	}
	if err := m.store.SetPeerMessageDelivery(ctx, string(id), mode); err != nil {
		return err
	}
	m.modes[id] = mode
	return nil
}

// loadModesLocked fills the mode cache from the store once. Caller holds m.mu.
func (m *Messages) loadModesLocked(ctx context.Context) error {
	if m.modes != nil {
		return nil
	}
	loaded, err := m.store.PeerMessageDeliveries(ctx)
	if err != nil {
		return err
	}
	m.modes = make(map[proto.PeerID]string, len(loaded))
	for peerID, mode := range loaded {
		m.modes[proto.PeerID(peerID)] = mode
	}
	return nil
}

// Record stores msg for its recipient. A nil receiver records nothing (no
// state store), and so does a failed insert: the message is then pushed as
// before, without an id, rather than dropped.
func (m *Messages) Record(ctx context.Context, msg state.PeerMessage) *state.PeerMessage {
	if m == nil {
		return nil
	}
	if err := m.store.InsertPeerMessage(ctx, &msg); err != nil {
		log.Printf("messages: record %s for %s: %v", msg.Kind, msg.PeerID, err)
		return nil
	}
	m.recordedMu.RLock()
	hooks := append([]func(state.PeerMessage){}, m.recorded...)
	m.recordedMu.RUnlock()
	for _, f := range hooks {
		f(msg)
	}
	return &msg
}

// Get returns one message ((nil, nil) when unknown).
func (m *Messages) Get(ctx context.Context, id string) (*state.PeerMessage, error) {
	return m.store.PeerMessage(ctx, id)
}

// AskMessageID is the id of peerID's newest message for ask cid ("" when
// none was recorded).
func (m *Messages) AskMessageID(ctx context.Context, peerID, cid string) (string, error) {
	return m.store.AskMessageID(ctx, peerID, cid)
}

// GetMany returns the messages with these ids, keyed by id.
func (m *Messages) GetMany(ctx context.Context, ids []string) (map[string]*state.PeerMessage, error) {
	return m.store.PeerMessagesByID(ctx, ids)
}

// List returns one recipient's messages, newest first.
func (m *Messages) List(ctx context.Context, filter state.PeerMessageFilter) ([]state.PeerMessage, error) {
	return m.store.ListPeerMessages(ctx, filter)
}

// MarkRead records that the body reached its recipient, on the record and
// on msg. Nil-safe and idempotent: OnRead hooks hear only the first time.
func (m *Messages) MarkRead(ctx context.Context, msg *state.PeerMessage) {
	if m == nil || msg == nil {
		return
	}
	changed, err := m.store.MarkPeerMessageRead(ctx, msg.ID)
	if err != nil {
		log.Printf("messages: mark %s read: %v", msg.ID, err)
		return
	}
	if msg.ReadAt == "" {
		msg.ReadAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if !changed {
		return
	}
	m.recordedMu.RLock()
	hooks := append([]func(state.PeerMessage){}, m.read...)
	m.recordedMu.RUnlock()
	for _, f := range hooks {
		f(*msg)
	}
}

// Read reports whether msg is read, as stored now: a reader elsewhere (an
// ACP inbox's handoff) may have read it since msg was loaded.
func (m *Messages) Read(ctx context.Context, msg *state.PeerMessage) bool {
	if msg == nil {
		return false
	}
	if msg.ReadAt != "" || m == nil {
		return msg.ReadAt != ""
	}
	cur, err := m.store.PeerMessage(ctx, msg.ID)
	return err == nil && cur != nil && cur.ReadAt != ""
}

// MarkReadByID is MarkRead for a message known by its id.
func (m *Messages) MarkReadByID(ctx context.Context, id string) {
	if m == nil || id == "" {
		return
	}
	msg, err := m.store.PeerMessage(ctx, id)
	if err != nil || msg == nil {
		return
	}
	m.MarkRead(ctx, msg)
}

// Discard drops the record of a message whose send failed outright, so the
// recipient never lists a message it was not sent. Nil-safe. The delete
// outlives ctx: a send that failed because its request was cancelled must
// still not leave its record behind.
func (m *Messages) Discard(ctx context.Context, msg *state.PeerMessage) {
	if m == nil || msg == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardTimeout)
	defer cancel()
	if err := m.store.DeletePeerMessage(ctx, msg.ID); err != nil {
		log.Printf("messages: discard %s: %v", msg.ID, err)
	}
}

// wireText is what goes on the wire for msg: the body, or when pull a nudge
// naming the message. It reports whether it nudged.
func wireText(msg *state.PeerMessage, body string, pull bool) (string, bool) {
	if msg == nil || !pull {
		return body, false
	}
	return Nudge(msg), true
}

// Nudge is the one-line pointer a pull recipient receives instead of msg's
// body. An ask nudge carries no hint of its own: the ask frame adds the reply
// hint after it, as it does after a body. Before the mail verbs its last line
// named read_message (LegacyNudge).
func Nudge(msg *state.PeerMessage) string {
	from := strings.TrimPrefix(firstNonEmpty(msg.FromName, msg.FromPeerID, "unknown"), "@")
	head := fmt.Sprintf("[message %s: %s from @%s, %d chars", msg.ID, msg.Kind, from, utf8.RuneCountInString(msg.Text))
	if n := len(msg.Attachments); n > 0 {
		head += fmt.Sprintf(", %d attachment(s)", n)
	}
	head += "]"
	if preview := MessagePreview(msg.Text); preview != "" {
		head += " " + preview
	}
	return head + fmt.Sprintf("\n↳ read(%q)", msg.ID)
}

// LegacyNudge is Nudge as delivered before the mail verbs, still read in
// transcripts written then.
func LegacyNudge(msg *state.PeerMessage) string {
	return strings.TrimSuffix(Nudge(msg), fmt.Sprintf("\n↳ read(%q)", msg.ID)) + fmt.Sprintf("\n↳ read_message(%q)", msg.ID)
}

// MessagePreview is the body's first non-empty line, clipped.
func MessagePreview(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > nudgePreviewRunes {
			runes := []rune(line)
			return string(runes[:nudgePreviewRunes-1]) + "…"
		}
		return line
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
