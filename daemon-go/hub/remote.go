package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// Cross-machine circles (rfcs/cross-machine-circles.md). This file is the
// target side: the /remote API another machine reaches through the relay,
// served in-process from the relay client and never on the HTTP mux.
// remote_source.go is the asking side.

const (
	remoteCreateHorizon = 6 * 24 * time.Hour
	remoteFutureSkew    = 5 * time.Minute
	remoteWaitCap       = 20 * time.Second
)

// machineLink is the relay client's cross-machine surface.
type machineLink interface {
	MachineRequest(ctx context.Context, machine, method, path string, body []byte) (int, []byte, error)
	Machines(ctx context.Context) ([]string, error)
}

type remoteMesh struct {
	// humanRepair is when repairHumanRemote last ran (unix nanos).
	humanRepair atomic.Int64
	link        machineLink
	store       *state.Store
	self        string // this machine's daemon_id
	epoch       string

	checking sync.Map // outbound ids being read back, single-flight

	// waiters counts the wait_on_ack calls blocked on each outbound ask. A
	// settlement while any waits is the waiter's to return (pull); once the
	// last leaves, the ask is back to the delivery it was opened with. It is
	// memory only, so a wait never outlives the daemon.
	waitMu  sync.Mutex
	waiters map[string]int

	// replyRefs are the files a holder's reply uploaded to the asker's
	// machine, per ask, while that reply closes it (#1205).
	refsMu    sync.Mutex
	replyRefs map[string][]remoteAttachmentRef
}

// wait registers a waiter on outbound ask id; leave ends it (once).
func (m *remoteMesh) wait(id string) (leave func()) {
	m.waitMu.Lock()
	if m.waiters == nil {
		m.waiters = map[string]int{}
	}
	m.waiters[id]++
	m.waitMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.waitMu.Lock()
			if m.waiters[id]--; m.waiters[id] <= 0 {
				delete(m.waiters, id)
			}
			m.waitMu.Unlock()
		})
	}
}

// waited reports whether a wait_on_ack call is blocked on outbound ask id.
func (m *remoteMesh) waited(id string) bool {
	if m == nil {
		return false
	}
	m.waitMu.Lock()
	defer m.waitMu.Unlock()
	return m.waiters[id] > 0
}

// WithRemote joins this daemon to its owner's other machines. It needs the
// ask lifecycle and the store, rehydrates records a restart left open, and
// guards every close of a remote-origin ask behind its durable result.
func (h *Hub) WithRemote(ctx context.Context, link machineLink, self string) error {
	if h.ask == nil || h.store == nil {
		return errors.New("remote: ask lifecycle and store are required")
	}
	epoch, err := h.store.StoreEpoch(ctx)
	if err != nil {
		return err
	}
	h.remote = &remoteMesh{link: link, store: h.store, self: self, epoch: epoch}
	h.ask.asks.SetCloseGuard(h.guardRemoteClose)
	return h.recoverRemote(ctx)
}

// RemoteHandler is the /remote API, for relay.Client.WithRemoteHandler.
func (h *Hub) RemoteHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /remote/peers", h.remotePeers)
	mux.HandleFunc("POST /remote/ask", h.remoteCreate("ask"))
	mux.HandleFunc("POST /remote/notify", h.remoteCreate("notify"))
	mux.HandleFunc("POST /remote/asks/{id}", h.remoteRead)
	mux.HandleFunc("POST /remote/settled", h.remoteSettled)
	mux.HandleFunc("POST /remote/cancel", h.remoteCancel)
	mux.HandleFunc("POST /remote/attachments", h.remoteAttachment)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.remote == nil || relay.RemoteMachine(r.Context()) == "" {
			writeJSONError(w, http.StatusForbidden, "remote requests come only through the relay")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// remoteReceipt is a record's state as the target reports it.
type remoteReceipt struct {
	ID          string  `json:"id"`
	State       string  `json:"state"`
	CloseReason string  `json:"close_reason,omitempty"`
	Reply       *string `json:"reply,omitempty"`
	// ReplyAttachments name the reply's files in the asker machine's store.
	ReplyAttachments []remoteAttachmentRef `json:"reply_attachments,omitempty"`
	Responder        string                `json:"responder,omitempty"`
	StoreEpoch       string                `json:"store_epoch"`
	// Read: a note from the human that its agent read while it was being
	// delivered (#1137).
	Read bool `json:"read,omitempty"`
	// DeliveryUncertain: the ask is open here, but whether its agent saw
	// it is unknown (the send may have landed; its receipt was lost), and
	// it is not sent again (#1369). The dispatch's delivery_uncertain trace
	// stage keeps it, so an identical repeat create of the still-open ask
	// says so too (#1435).
	DeliveryUncertain bool `json:"delivery_uncertain,omitempty"`
	// Undelivered: the open ask's agent's copy never reached it (expired,
	// lost or dropped); "" when it did or nothing says. State, as a local
	// ask's is: every read carries it. The ask stays open (#1470).
	Undelivered string `json:"undelivered,omitempty"`
}

// dispatchOutcome is what a dispatch learned besides the committed record.
type dispatchOutcome struct {
	read      bool // the human's note was read as it was delivered
	uncertain bool // an open ask whose delivery to its agent is unknown
}

type remotePeer struct {
	PeerID      string `json:"peer_id"`
	DisplayName string `json:"display_name"`
	Circle      string `json:"circle"`
	Status      string `json:"status"`
	Backend     string `json:"backend"`
	Description string `json:"description,omitempty"`
	Project     string `json:"project,omitempty"`
}

type remotePeersRequest struct {
	From state.RemotePrincipal `json:"from"`
	Name string                `json:"name,omitempty"`
}

type remoteCreateRequest struct {
	ID            string                `json:"id"`
	From          state.RemotePrincipal `json:"from"`
	ToPeer        string                `json:"to_peer"`
	Text          string                `json:"text"`
	ExpectedEpoch string                `json:"expected_epoch"`
	// Thread and InReplyTo ride along at dispatch (not stored): a note to
	// the human threads under the human's ask here, and either may say
	// what it replies to (rfcs/machines.md).
	Thread    string `json:"thread,omitempty"`
	InReplyTo string `json:"in_reply_to,omitempty"`
	// Attachments name files the source uploaded to this machine's store
	// first (#1134); they ride along at dispatch, as Thread does.
	Attachments []remoteAttachmentRef `json:"attachments,omitempty"`
	// ReadsUncertain: the source reads a receipt's delivery_uncertain
	// (#1369). A source that does not say so (an older daemon) would take
	// such a receipt for a plain delivery, so it hears 502 instead: its
	// unknown-outcome path, which warns, never resends, and reads back.
	ReadsUncertain bool `json:"reads_delivery_uncertain,omitempty"`
}

type remoteReadRequest struct {
	From state.RemotePrincipal `json:"from"`
	Wait float64               `json:"wait"`
}

type remoteSettledRequest struct {
	ID               string                `json:"id"`
	CloseReason      string                `json:"close_reason"`
	Reply            *string               `json:"reply,omitempty"`
	ReplyAttachments []remoteAttachmentRef `json:"reply_attachments,omitempty"`
	StoreEpoch       string                `json:"store_epoch"`
}

func (m *remoteMesh) receipt(r state.RemoteInbound, responder string) remoteReceipt {
	return remoteReceipt{ID: r.ID, State: r.State, CloseReason: r.CloseReason, Reply: r.Reply, ReplyAttachments: idRefs(r.ReplyAttachments), Responder: responder, StoreEpoch: m.epoch}
}

// remoteTarget is a local peer a remote principal may reach: in the
// principal's shared circle, addressable, and with no circle-bypassing role.
// remoteTarget is whether from may reach p here. The owner's human, on
// this machine or another, is reached by any of the owner's agents; the
// human principal reaches any agent, whatever its circle (it is the
// owner); an agent reaches only its own shared circle (rfcs/machines.md).
func (h *Hub) remoteTarget(from state.RemotePrincipal, p *proto.Peer) bool {
	if p == nil {
		return false
	}
	if human, _ := h.humanPeer(); human != "" && p.PeerID == human {
		return !from.IsHuman()
	}
	if p.Role.BypassesCircles() || proto.RequireAddressable(nil, p) != nil || !h.listedByDefault(p) {
		return false
	}
	return from.IsHuman() || (proto.SharedCircle(from.Circle) && p.Circle == from.Circle)
}

func validPrincipal(from state.RemotePrincipal) error {
	if from.PeerID == "" || from.DisplayName == "" {
		return errors.New("from must name the sending peer")
	}
	return nil
}

// remoteNameMatches is whether a lookup by name finds p: its display name
// or peer_id, or "human" for the owner's human whatever it is called here.
// The human is found only by name: a listing (discovery, a broadcast's
// fan-out) never includes it, as a local broadcast never reaches it.
func (h *Hub) remoteNameMatches(name string, p *proto.Peer) bool {
	human, _ := h.humanPeer()
	if human != "" && p.PeerID == human {
		return name == remoteHumanName || name == string(human)
	}
	return name == "" || string(p.DisplayName) == name || string(p.PeerID) == name
}

func (h *Hub) remotePeers(w http.ResponseWriter, r *http.Request) {
	var req remotePeersRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validPrincipal(req.From); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	peers := []remotePeer{}
	for _, p := range h.reg.GetAllPeers() {
		if !h.remoteTarget(req.From, p) || !h.remoteNameMatches(req.Name, p) {
			continue
		}
		// A listing (discovery, a broadcast's fan-out) is of peers online
		// now, as a local list is. A peer named is found offline too, so a
		// send to it does what a local send to an offline peer does.
		if req.Name == "" && p.Status != proto.StatusOnline && p.Status != proto.StatusBusy {
			continue
		}
		project, _ := p.Metadata["project"].(string)
		peers = append(peers, remotePeer{PeerID: string(p.PeerID), DisplayName: string(p.DisplayName), Circle: p.Circle, Status: string(p.Status), Backend: string(p.Backend), Description: p.Description, Project: project})
	}
	writeJSON(w, http.StatusOK, map[string]any{"peers": peers, "store_epoch": h.remote.epoch})
}

// remoteIDTime reads the creation time an id carries: <kind>-<unix>-<32 hex>.
func remoteIDTime(kind, id string) (int64, bool) {
	rest, ok := strings.CutPrefix(id, kind+"-")
	if !ok {
		return 0, false
	}
	stamp, token, ok := strings.Cut(rest, "-")
	if !ok || len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" {
		return 0, false
	}
	unix, err := strconv.ParseInt(stamp, 10, 64)
	return unix, err == nil && unix > 0
}

func newRemoteID(kind string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%d-%s", kind, time.Now().Unix(), hex.EncodeToString(b[:]))
}

func remoteIDKind(id string) string {
	if strings.HasPrefix(id, "notif-") {
		return "notify"
	}
	return "ask"
}

func idPrefix(kind string) string {
	if kind == "notify" {
		return "notif"
	}
	return "ask"
}

// remoteCreate records a request before dispatching it, then dispatches at
// most once. A known id returns its receipt and dispatches nothing.
func (h *Hub) remoteCreate(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req remoteCreateRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		// Refused before anything is stored; the sending daemon turns the 413
		// into send_failed with this detail for its caller.
		if writeTextTooLong(w, service.CheckMessage(req.Text)) {
			return
		}
		ctx, fromMachine, now := r.Context(), relay.RemoteMachine(r.Context()), time.Now()
		created, ok := remoteIDTime(idPrefix(kind), req.ID)
		switch {
		case !ok:
			writeJSONError(w, http.StatusBadRequest, "malformed id")
			return
		case created < now.Add(-remoteCreateHorizon).Unix() || created > now.Add(remoteFutureSkew).Unix():
			writeJSONError(w, http.StatusBadRequest, "stale id")
			return
		case req.ExpectedEpoch != h.remote.epoch:
			writeJSONError(w, http.StatusConflict, map[string]any{"error": "epoch_changed", "store_epoch": h.remote.epoch})
			return
		}
		if err := validPrincipal(req.From); err != nil {
			writeJSONError(w, http.StatusForbidden, err.Error())
			return
		}
		target, found := h.reg.GetPeer(proto.PeerID(req.ToPeer))
		if !found || !h.remoteTarget(req.From, target) {
			writeJSONError(w, http.StatusNotFound, "no reachable peer "+req.ToPeer+" for "+req.From.DisplayName)
			return
		}
		attachments, err := h.boundAttachments(req.Attachments)
		if err != nil {
			writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		record, fresh, err := h.store.CreateInbound(ctx, state.RemoteInbound{
			ID: req.ID, Kind: kind, FromMachine: fromMachine, From: req.From,
			ToPeerID: string(target.PeerID), Text: req.Text, CreatedAt: created,
		})
		if errors.Is(err, state.ErrRemoteConflict) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		var out dispatchOutcome
		if fresh {
			// Dispatch is not cut short by the caller going away: a send
			// abandoned halfway is exactly the ambiguity to avoid.
			if record, out, err = h.dispatchRemote(context.WithoutCancel(ctx), record, target, req.Thread, req.InReplyTo, attachments); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "outcome not recorded: "+err.Error())
				return
			}
		} else if record.State == state.RemoteOpen {
			// A lookup that fails is no proof it landed cleanly: answered
			// as uncertain, never sent again (#1435 review).
			var lerr error
			if out.uncertain, lerr = h.deliveryWasUncertain(ctx, record.ID); lerr != nil {
				out.uncertain = true
			}
		}
		if out.uncertain && !req.ReadsUncertain {
			writeJSONError(w, http.StatusBadGateway, "delivery uncertain: the agent's connection ended before it confirmed; the ask is open here and is not sent again")
			return
		}
		receipt := h.remote.receipt(record, string(target.DisplayName))
		receipt.Read, receipt.DeliveryUncertain = out.read, out.uncertain
		writeJSON(w, http.StatusOK, receipt)
	}
}

// deliveryWasUncertain reports whether a recorded request's dispatch was
// uncertain (its delivery_uncertain stage), for a repeat of its create.
func (h *Hub) deliveryWasUncertain(ctx context.Context, id string) (bool, error) {
	stages, err := h.store.StagesFor(ctx, id)
	if err != nil {
		log.Printf("remote: stages of %s: %v", id, err)
		return false, err
	}
	for _, st := range stages {
		// Its own dispatch's stage, not an inbox item's on the same trace
		// (the human forwarding it on, #1435 review).
		if _, item := st.Detail["item_id"]; st.Stage == state.StageDeliveryUncertain && !item {
			return true, nil
		}
	}
	return false, nil
}

// remoteSender is how a remote principal is named to a local agent.
func remoteSender(from state.RemotePrincipal, machine string) string {
	return from.DisplayName + "@" + machine
}

// deliverySender is who a remote request is delivered as: the owner's
// human as this machine's human (the agent sees @human, and the answer
// still settles back to the source through the registered ask), anyone
// else as name@machine.
func deliverySender(from state.RemotePrincipal, machine string) string {
	if from.IsHuman() {
		return remoteHumanName
	}
	return remoteSender(from, machine)
}

// dispatchRemote hands a freshly recorded request to the local transport,
// once, and returns the record as committed afterwards. A definite refusal
// settles it not_delivered; a send that may have landed never does: an ask
// stays open for its recipient (the TTL ends it if nothing came through) and
// a notify settles uncertain. A failed write is an error, so the source
// treats the outcome as unknown rather than trusting a receipt nobody kept.
func (h *Hub) dispatchRemote(ctx context.Context, record state.RemoteInbound, target *proto.Peer, thread, inReplyTo string, attachments []map[string]any) (state.RemoteInbound, dispatchOutcome, error) {
	// Inside the relay's own deadline, so the source hears the outcome. A
	// cross-machine message is dispatched at most once (rfcs/
	// cross-machine-circles.md): one that may have landed is never sent
	// again, and reads as uncertain (#1369).
	ctx, cancel := context.WithTimeout(service.AtMostOnce(ctx), remoteWaitCap)
	defer cancel()
	sender := deliverySender(record.From, record.FromMachine)
	// An agent on another machine is named in the human's inbox by its
	// remote id, so the human can reply to it and its items join its
	// conversation.
	var senderID proto.PeerID
	if !record.From.IsHuman() {
		senderID = proto.RemotePeerID(record.FromMachine, record.From.PeerID)
	}
	if record.Kind == "notify" {
		// A reply to the human's own mail names it by the id this machine
		// gave it (homeReplyRef): the human's sent item here (#798).
		if human, _ := h.humanPeer(); inReplyTo != "" && human != "" && target.PeerID == human {
			if sent, err := h.store.OutboundItemByTrace(ctx, inReplyTo); err == nil && sent != nil {
				inReplyTo = sent.ID
			}
		}
		res, err := h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: sender, ToPeer: string(target.PeerID), Text: record.Text, Attachments: attachments, BypassCircle: true, DeliveryID: record.ID, NoFallbackQueue: true,
			ThreadID: thread, InReplyTo: inReplyTo, SenderID: senderID})
		switch {
		case err == nil && res.Queued():
			// Held for a busy recipient's next turn: accepted here, not yet seen.
			if _, err := h.store.SettleInbound(ctx, record.ID, "queued", nil, nil, time.Now().Unix()); err != nil {
				return record, dispatchOutcome{}, err
			}
		case err == nil && res.Delivered():
			if _, err := h.store.AdvanceInbound(ctx, record.ID, state.RemoteDispatching, state.RemoteDelivered); err != nil {
				return record, dispatchOutcome{}, err
			}
		case err != nil && ambiguousSend(err):
			if _, err := h.store.SettleInbound(ctx, record.ID, "uncertain", nil, nil, time.Now().Unix()); err != nil {
				return record, dispatchOutcome{}, err
			}
		default:
			if _, err := h.store.SettleInbound(ctx, record.ID, "not_delivered", nil, nil, time.Now().Unix()); err != nil {
				return record, dispatchOutcome{}, err
			}
		}
		// Pushed into the agent's context, the human's note is read now: its
		// receipt rides back on the create receipt (#1137).
		read := err == nil && record.From.IsHuman() && h.messageRead(ctx, res.MessageID)
		got, err := h.store.GetInbound(ctx, record.ID)
		return got, dispatchOutcome{read: read}, err
	}
	if _, err := h.registerRemoteAsk(ctx, record, target.DisplayName, attachments); err != nil {
		if _, serr := h.store.SettleInbound(ctx, record.ID, "not_delivered", nil, nil, time.Now().Unix()); serr != nil {
			return record, dispatchOutcome{}, serr
		}
		got, err := h.store.GetInbound(ctx, record.ID)
		return got, dispatchOutcome{}, err
	}
	_, sendErr := h.ask.delivery.DeliverAsk(ctx, service.DeliverAskParams{
		FromPeer: sender, ToPeer: string(target.PeerID), Text: record.Text, Attachments: attachments,
		CorrelationID: record.ID, BypassCircle: true, InReplyTo: inReplyTo, SenderID: senderID,
		// The human's send waits for an agent with no live connection, as
		// a local one does (#762 item 2).
		DeferUnreachable: record.From.IsHuman(),
	})
	if sendErr != nil && !ambiguousSend(sendErr) {
		// The guard commits not_delivered as the ask closes.
		if _, closed := h.ask.asks.Close(ctx, record.ID, "not_delivered"); !closed {
			return record, dispatchOutcome{}, errors.New("could not record not_delivered")
		}
		got, err := h.store.GetInbound(ctx, record.ID)
		return got, dispatchOutcome{}, err
	}
	var openErr error
	if sendErr != nil {
		// Its doubt is on the record as it opens (#1435).
		_, openErr = h.store.OpenInboundUncertain(context.WithoutCancel(ctx), record.ID, state.RemoteDispatching, record.ToPeerID)
	} else {
		_, openErr = h.store.AdvanceInbound(ctx, record.ID, state.RemoteDispatching, state.RemoteOpen)
	}
	if openErr != nil {
		return record, dispatchOutcome{}, openErr
	}
	// Open either way; a send that may have landed is not sent again, and
	// the source is told its delivery is unknown, unless the agent has
	// already answered (the reply settled it during the send).
	got, err := h.store.GetInbound(ctx, record.ID)
	return got, dispatchOutcome{uncertain: sendErr != nil && got.State == state.RemoteOpen}, err
}

// messageRead reports whether the agent message id was read.
func (h *Hub) messageRead(ctx context.Context, id string) bool {
	if id == "" || h.messages == nil {
		return false
	}
	msg, err := h.store.PeerMessage(ctx, id)
	return err == nil && msg != nil && msg.ReadAt != ""
}

// ambiguousSend is a transport error after the frame may have left: a
// failed or timed-out socket write, a timeout or cancellation waiting for
// the delivery ack, or a receipt lost with its socket. Everything else (unknown or unreachable target, no
// socket at all, an injection the pane refused) is a definite refusal.
func ambiguousSend(err error) bool {
	if errors.Is(err, service.ErrReceiptLost) { // written, then its socket ended unanswered
		return true
	}
	if errors.Is(err, service.ErrNotConnected) {
		return false
	}
	return errors.Is(err, service.ErrTransportUnavailable) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// registerRemoteAsk puts a remote-origin ask in the tracker as a pull ask:
// the reply stays on the ask for the source to read.
func (h *Hub) registerRemoteAsk(ctx context.Context, record state.RemoteInbound, toName proto.DisplayName, attachments []map[string]any) (string, error) {
	return h.ask.asks.Register(ctx, service.RegisterAskParams{
		CorrelationID: record.ID,
		FromPeerID:    proto.RemotePeerID(record.FromMachine, record.From.PeerID),
		FromPeerName:  proto.DisplayName(remoteSender(record.From, record.FromMachine)),
		ToPeerID:      proto.PeerID(record.ToPeerID),
		ToPeerName:    toName,
		Text:          record.Text,
		Attachments:   attachments,
		ReplyDelivery: "pull",
		CreatedAt:     time.Unix(record.CreatedAt, 0),
	})
}

// GuardRemoteCloses settles remote-origin asks durably on every close, relay
// or not. A run with the relay off still restores open remote-origin asks
// (#718); closing one without settling its remote_inbound row would let the
// next relay-on start rehydrate it, answered, as open again (#729).
func (h *Hub) GuardRemoteCloses() {
	if h.ask != nil && h.store != nil {
		h.ask.asks.SetCloseGuard(h.guardRemoteClose)
	}
}

// guardRemoteClose commits a remote-origin ask's result before the tracker
// closes it; a failed commit keeps the ask open. After the commit the source
// is told once, off the tracker's lock, when the relay is up; otherwise the
// source reads the result back once it can reach this machine.
func (h *Hub) guardRemoteClose(ask *service.Ask, reason string) error {
	machine, _, ok := proto.ParseRemotePeerID(ask.FromPeerID)
	if !ok || h.store == nil {
		return nil
	}
	ctx := context.Background()
	// The reply's files, uploaded to the asker's machine before this close
	// (shipReplyAttachments), settle with it.
	refs := h.remote.takeReplyRefs(ask.CorrelationID)
	won, err := h.store.SettleInbound(ctx, ask.CorrelationID, reason, ask.ReplyText, refIDs(refs), time.Now().Unix())
	if err != nil {
		return err
	}
	if won && h.remote != nil {
		go h.pushSettled(machine, remoteSettledRequest{ID: ask.CorrelationID, CloseReason: reason, Reply: ask.ReplyText, ReplyAttachments: refs, StoreEpoch: h.remote.epoch})
	}
	return nil
}

// pushSettled tells the source machine one ask settled. A lost push is
// recovered by the source reading the record back.
func (h *Hub) pushSettled(machine string, settled remoteSettledRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	body, _ := json.Marshal(settled)
	if status, _, err := h.remote.link.MachineRequest(ctx, machine, http.MethodPost, "/remote/settled", body); err != nil || status >= 300 {
		log.Printf("remote %s: settlement push to %s: status %d err %v (source reads it back)", settled.ID, machine, status, err)
	}
}

// noteRead is the read receipt of a note from the owner's human that came
// from another machine (#1137): its agent read it here, after its dispatch
// (one read by then rides on the create receipt). It is pushed to the
// sending machine through /remote/settled, best effort, as a settlement is.
func (h *Hub) noteRead(ctx context.Context, m state.PeerMessage) {
	if h.remote == nil || h.store == nil || m.TraceID == "" || remoteIDKind(m.TraceID) != "notify" {
		return
	}
	record, err := h.store.GetInbound(ctx, m.TraceID)
	if err != nil || record.Kind != "notify" || !record.From.IsHuman() {
		return
	}
	h.pushSettled(record.FromMachine, remoteSettledRequest{ID: record.ID, CloseReason: remoteReadReason, StoreEpoch: h.remote.epoch})
}

// remoteReadReason is a note's read receipt on /remote/settled: a notify's
// one result is that its recipient read it.
const remoteReadReason = "read"

// remoteRead is the recorded origin reading its request, optionally waiting
// for it to settle. An unknown id inside the create horizon is fenced, so a
// late create can no longer dispatch it.
func (h *Hub) remoteRead(w http.ResponseWriter, r *http.Request) {
	var req remoteReadRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx, id, fromMachine := r.Context(), r.PathValue("id"), relay.RemoteMachine(r.Context())
	created, ok := remoteIDTime(idPrefix(remoteIDKind(id)), id)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "malformed id")
		return
	}
	horizon := time.Now().Add(-remoteCreateHorizon).Unix()
	record, err := h.store.ReadInbound(ctx, id, fromMachine, req.From.PeerID, created, horizon)
	if err == nil && record.State != state.RemoteSettled && record.Kind == "ask" && req.Wait > 0 {
		wait := min(time.Duration(req.Wait*float64(time.Second)), remoteWaitCap)
		_, _ = h.ask.asks.WaitForResolution(ctx, id, wait, true)
		record, err = h.store.ReadInbound(ctx, id, fromMachine, req.From.PeerID, created, horizon)
	}
	switch {
	case errors.Is(err, state.ErrRemoteNotFound):
		writeJSONError(w, http.StatusForbidden, "not this origin's request")
	case errors.Is(err, state.ErrRemoteExpired):
		writeJSONError(w, http.StatusGone, map[string]any{"error": "expired", "store_epoch": h.remote.epoch})
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	default:
		responder := record.ToPeerID
		if p, ok := h.reg.GetPeer(proto.PeerID(record.ToPeerID)); ok {
			responder = string(p.DisplayName)
		}
		receipt := h.remote.receipt(record, responder)
		if record.State != state.RemoteSettled && record.Kind == "ask" {
			h.ask.asks.NoteUndelivered(ctx, id)
			receipt.Undelivered = h.ask.asks.UndeliveredReason(id)
		}
		writeJSON(w, http.StatusOK, receipt)
	}
}

// recoverRemote runs once at startup. Notifies caught mid-dispatch are
// settled uncertain and never dispatched again; asks that were dispatching
// or open go back in the tracker with their original age, so an ack still
// settles them and the TTL still ends them. Outbound asks get their tracker
// projection back from their envelope.
func (h *Hub) recoverRemote(ctx context.Context) error {
	inbound, err := h.store.InboundInStates(ctx, state.RemoteDispatching, state.RemoteOpen)
	if err != nil {
		return err
	}
	for _, record := range inbound {
		if record.Kind == "notify" {
			_, _ = h.store.SettleInbound(ctx, record.ID, "uncertain", nil, nil, time.Now().Unix())
			continue
		}
		name := proto.DisplayName(record.ToPeerID)
		if p, ok := h.reg.GetPeer(proto.PeerID(record.ToPeerID)); ok {
			name = p.DisplayName
		}
		// Delivered at dispatch with its attachments; a restored ask keeps
		// them, and this registers only one the tracker lost.
		if _, err := h.registerRemoteAsk(ctx, record, name, nil); err != nil {
			log.Printf("remote %s: rehydrate: %v", record.ID, err)
		}
	}
	outbound, err := h.store.UnsettledOutbound(ctx)
	if err != nil {
		return err
	}
	for _, row := range outbound {
		if row.ReplyDelivery == replyDelegate {
			continue // the delegated ask it carries is its projection
		}
		h.registerOutboundAsk(ctx, row)
	}
	return nil
}
