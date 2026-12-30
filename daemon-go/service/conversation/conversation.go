// Package conversation projects the daemon's records into the human's
// conversations (chat-activity-gateway, epic #740). It is a pure function from
// records to items: the hub loads the records and supplies a Lookup for what
// only live state knows (names, open asks); nothing here touches storage.
//
// A conversation is (human, peer). Every item belongs to exactly one: its
// thread root's other party. The v1 wire shapes are section 2a of the design.
package conversation

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// Zoom levels: the three positions of the slider, Direct | Chatter | All.
const (
	ZoomDirect  = "direct"
	ZoomChatter = "chatter"
	ZoomAll     = "all"
)

// AllPeers is the peer value for the Every agent view.
const AllPeers = "*"

// ExcerptLen bounds an item's excerpt, in runes; bodies are pulled by id.
const ExcerptLen = 200

// TextCap is the most of a Direct item's body an item carries as text, in
// bytes; a longer body is cut at a rune boundary and says text_cut.
const TextCap = 8192

// Party is one end of an item.
type Party struct {
	PeerID string `json:"peer_id,omitempty"`
	Name   string `json:"name"`
	Role   string `json:"role,omitempty"`
	// Label is the name a person reads for the party (proto.Labels).
	Label string `json:"label,omitempty"`
}

// Answer is the human's answer to an ask, folded under it.
type Answer struct {
	Text     string  `json:"text"`
	OptionID *string `json:"option_id"`
	Surface  string  `json:"surface,omitempty"`
	At       string  `json:"at,omitempty"`
}

// Resolution is how an item closed without the human (#732, #733).
type Resolution struct {
	State  string `json:"state"`
	By     string `json:"by,omitempty"`
	ByName string `json:"by_name,omitempty"`
	Reason string `json:"reason,omitempty"`
	At     string `json:"at,omitempty"`
}

// Option is one choice of a choice ask.
type Option struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// Item is one entry of a conversation (design section 2a).
type Item struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Kind     string `json:"kind"`
	Type     string `json:"type"`
	Peer     string `json:"peer"`
	PeerName string `json:"peer_name"`
	// PeerLabel is the item's agent as a person reads it (proto.Labels).
	PeerLabel string `json:"peer_label,omitempty"`
	From      Party  `json:"from"`
	// To is omitted when the item has no recipient (a transcript turn, a
	// peer event), so no surface draws an arrow to "an agent".
	To      *Party `json:"to,omitempty"`
	Excerpt string `json:"excerpt"`
	// Text is a Direct item's whole body, up to TextCap bytes; TextCut is
	// true when even that was cut. Chatter and All items carry only the
	// excerpt.
	Text      string `json:"text,omitempty"`
	TextCut   bool   `json:"text_cut,omitempty"`
	CreatedAt string `json:"created_at"`
	Unread    bool   `json:"unread"`
	State     string `json:"state,omitempty"`
	// ReadAt is when the agent read the human's own mail (state read).
	ReadAt        string `json:"read_at,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	ThreadID      string `json:"thread_id,omitempty"`
	InReplyTo     string `json:"in_reply_to,omitempty"`
	QuestionKind  string `json:"question_kind,omitempty"`
	// QuestionScope is the question's scope as its asker set it, such as
	// "tool_permission" for an approval a surface may Deny.
	QuestionScope string      `json:"question_scope,omitempty"`
	Options       []Option    `json:"options,omitempty"`
	Answer        *Answer     `json:"answer,omitempty"`
	Resolution    *Resolution `json:"resolution,omitempty"`
	Surface       string      `json:"surface,omitempty"`
	DirectAnchor  string      `json:"direct_anchor,omitempty"`
	// Delivery is the human's own item's delivery (trace) id, shared with
	// its peer-message copy; it links replies to that copy (Linked.Copies).
	Delivery string `json:"-"`
	// DeliveryState is "uncertain" for a send that may have landed
	// unconfirmed and is not sent again, with DeliveryWarning the text to
	// show beside it, never a retry (#1435). Read from the item's delivery
	// trace, so a reload keeps it. (Delivery above is the trace id.)
	DeliveryState   string `json:"delivery,omitempty"`
	DeliveryWarning string `json:"delivery_warning,omitempty"`
	// MessageID is the msg- id a send of the human's became (the id the
	// agent's transcript turn names), when exactly one matches (#876).
	MessageID string `json:"message_id,omitempty"`
	// Turn is the agent's turn this item was sent in, on the last agent
	// item of that turn in a Direct page: the summary line under it.
	Turn *Turn `json:"turn,omitempty"`
}

// Turn summarises one agent turn from its runtime transcript: when it
// started (the prompt) and ended (absent while it runs), its own tool calls
// and how many of them started a subagent. Clients open the agent's work at
// it by session_id and turn_id (GET /peers/{id}/timeline?around=).
type Turn struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	Tools     int    `json:"tools"`
	Subagents int    `json:"subagents"`
	// Result is a finished turn's done card, read from its own tool calls;
	// absent while it runs, or when it changed, tested and opened nothing.
	Result *TurnResult `json:"result,omitempty"`
}

// TurnResult is what a finished turn did, each part absent when it did not.
type TurnResult struct {
	Changes *TurnChanges `json:"changes,omitempty"`
	Tests   *TurnTests   `json:"tests,omitempty"`
	PR      string       `json:"pr,omitempty"`
}

// TurnChanges sums the turn's edits, its subagents' included.
type TurnChanges struct {
	Added   int `json:"added"`
	Removed int `json:"removed"`
	Files   int `json:"files"`
}

// TurnTests is the turn's last test run. Passed is null when the run's
// result isn't the command's own (a pipe or a later step after it).
type TurnTests struct {
	Command string `json:"command"`
	Passed  *bool  `json:"passed"`
}

// An item, an open ask and a party that name a peer on another machine by
// its remote: id also carry `remote`, that id in its parts (proto.Remote),
// so clients match an agent by machine and peer id without parsing ids.

func (it Item) MarshalJSON() ([]byte, error) {
	type plain Item
	return json.Marshal(struct {
		plain
		Remote *proto.RemoteRef `json:"remote,omitempty"`
	}{plain(it), proto.Remote(it.Peer)})
}

func (p Party) MarshalJSON() ([]byte, error) {
	type plain Party
	return json.Marshal(struct {
		plain
		Remote *proto.RemoteRef `json:"remote,omitempty"`
	}{plain(p), proto.Remote(p.PeerID)})
}

func (a OpenAsk) MarshalJSON() ([]byte, error) {
	type plain OpenAsk
	return json.Marshal(struct {
		plain
		Remote *proto.RemoteRef `json:"remote,omitempty"`
	}{plain(a), proto.Remote(a.Peer)})
}

// OpenAsk is one entry of open_asks: an ask waiting on the human.
type OpenAsk struct {
	ID            string `json:"id"`
	Peer          string `json:"peer"`
	PeerName      string `json:"peer_name"`
	PeerLabel     string `json:"peer_label,omitempty"`
	CorrelationID string `json:"correlation_id"`
	Excerpt       string `json:"excerpt"`
	CreatedAt     string `json:"created_at"`
	QuestionKind  string `json:"question_kind,omitempty"`
	QuestionScope string `json:"question_scope,omitempty"`
}

// Lookup is what only live state knows.
type Lookup interface {
	// Human is the human peer's id.
	Human() string
	// Peer names a peer id: its display name and role. ok is false for an
	// id the daemon does not know (a retired peer); the record's own name
	// is used then.
	Peer(id string) (name, role string, ok bool)
	// Label is a peer's label (proto.Labels: the name a person reads, the
	// same on every surface), "" for the human or a peer with no name.
	Label(id string) string
	// OpenAsk reports whether the human can still answer the ask item.
	OpenAsk(item *state.InboxItem) bool
	// SendState is the human's own send's state as the tracker knows it:
	// "open" while its agent holds it, how it closed for a close not yet
	// recorded on the item, "" when the tracker no longer has it.
	SendState(item *state.InboxItem) string
	// IsHuman reports whether a recorded sender id or name is the human:
	// its peer id, or a surface it wrote through ("dashboard", an old
	// Telegram bridge id). Older rows recorded those (#740).
	IsHuman(idOrName string) bool
}

// humanParty is the human as an item's party.
func humanParty(look Lookup) Party {
	return Party{PeerID: look.Human(), Name: "human", Role: "human"}
}

// surfaceNames maps stored surface names to the names clients show: the app
// and the web, whatever a layer once called them.
var surfaceNames = map[string]string{"ios": "app", "dashboard": "web", "api": ""}

// Surface is a stored surface name as clients see it.
func Surface(name string) string {
	if mapped, ok := surfaceNames[name]; ok {
		return mapped
	}
	return name
}

// Excerpt is text's first ExcerptLen runes on one line.
// Body is text as a Direct item carries it: whole up to TextCap bytes,
// else cut at the last rune boundary within the cap, and cut reports it.
func Body(text string) (body string, cut bool) {
	if len(text) <= TextCap {
		return text, false
	}
	end := TextCap
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end], true
}

// Excerpt is a one-line plain-text preview of text: markdown markers
// stripped (plainMarkdown; the item's text keeps them), whitespace
// flattened, and cut at ExcerptLen runes.
func Excerpt(text string) string {
	flat := strings.Join(strings.Fields(plainMarkdown(text)), " ")
	if utf8.RuneCountInString(flat) <= ExcerptLen {
		return flat
	}
	runes := []rune(flat)
	return string(runes[:ExcerptLen-1]) + "…"
}

// Place is every inbox item's conversation: its thread root's other party.
// The thread is followed up to three hops: an answer to the human's ask goes
// to that ask, and an in_reply_to that names an item, or an ask by its
// correlation id, goes to it. A cycle stops at its oldest item. All of the
// human's items are placed at once, so an item's home never depends on which
// page or view loaded it.
func Place(rows []state.InboxIndexRow) map[string]string {
	byID := make(map[string]*state.InboxIndexRow, len(rows))
	outByCID := map[string]*state.InboxIndexRow{}
	askByCID := map[string]*state.InboxIndexRow{}
	for i := range rows {
		r := &rows[i]
		byID[r.ID] = r
		if r.CorrelationID == "" {
			continue
		}
		if r.Direction == state.InboxOut {
			outByCID[r.CorrelationID] = r
		} else if r.Kind == "ask" {
			askByCID[r.CorrelationID] = r
		}
	}
	parent := func(r *state.InboxIndexRow) *state.InboxIndexRow {
		if r.Direction == state.InboxIn && r.Kind == "answer" && r.CorrelationID != "" {
			if ask := outByCID[r.CorrelationID]; ask != nil {
				return ask
			}
		}
		if r.InReplyTo == "" {
			return nil
		}
		if p := byID[r.InReplyTo]; p != nil {
			return p
		}
		if p := outByCID[r.InReplyTo]; p != nil {
			return p
		}
		return askByCID[r.InReplyTo]
	}
	place := make(map[string]string, len(rows))
	for i := range rows {
		cur := &rows[i]
		visited := map[string]bool{cur.ID: true}
		oldest := cur
		for hop := 0; hop < 3; hop++ {
			next := parent(cur)
			if next == nil {
				break
			}
			if visited[next.ID] {
				cur = oldest // a cycle: its oldest item is the root
				break
			}
			visited[next.ID] = true
			cur = next
			if cur.CreatedAt < oldest.CreatedAt {
				oldest = cur
			}
		}
		if cur.Direction == state.InboxOut {
			place[rows[i].ID] = cur.ToPeerID
		} else {
			place[rows[i].ID] = cur.FromPeerID
		}
	}
	return place
}

// Direct projects the human's inbox items into Direct items, in the order
// given, each in the conversation place gives it (its own other party when
// place has no entry).
func Direct(items []state.InboxItem, place map[string]string, look Lookup) []Item {
	out := make([]Item, 0, len(items))
	for i := range items {
		peer := place[items[i].ID]
		if peer == "" {
			peer = otherParty(&items[i])
		}
		out = append(out, project(&items[i], peer, look))
	}
	return out
}

func otherParty(item *state.InboxItem) string {
	if item.Direction == state.InboxOut {
		return item.ToPeerID
	}
	return item.FromPeerID
}

func project(item *state.InboxItem, peer string, look Lookup) Item {
	human := humanParty(look)
	out := Item{
		ID: item.ID, Source: "inbox", Type: "message",
		Peer: peer, PeerName: peerName(peer, item, look), PeerLabel: look.Label(peer),
		Excerpt: Excerpt(item.Text), CreatedAt: item.CreatedAt,
		CorrelationID: item.CorrelationID, InReplyTo: item.InReplyTo,
	}
	out.Text, out.TextCut = Body(item.Text)
	out.DeliveryState, out.DeliveryWarning = item.Delivery, item.DeliveryWarning
	if item.Direction == state.InboxOut {
		out.Kind = "message"
		out.From = human
		to := party(item.ToPeerID, item.ToName, look)
		out.To = &to
		for _, push := range item.Pushes {
			if push.Surface != "" {
				out.Surface = Surface(push.Surface)
				break
			}
		}
		out.ThreadID = item.CorrelationID
		out.Delivery = item.TraceID
		if item.Kind == "ask" && item.CorrelationID != "" {
			// A send is tracked until its agent answers (#762 item 5).
			out.State = sendState(item, look)
		} else {
			// Mail: sent, then read once its agent has it.
			out.State = MailSent
			if item.ReadSurface == state.ReadByRecipient {
				out.State, out.ReadAt = MailRead, item.ReadAt
			}
			switch item.Resolution {
			case "lost":
				out.State = "lost" // given up undelivered (#1009)
			case "failed":
				out.State = "failed" // refused when it was sent (#1150); clients read Not delivered
			}
		}
		if item.Resolution != "" {
			out.Resolution = &Resolution{
				State: item.Resolution, By: item.ResolvedBy, ByName: ResolverName(item, look),
				Reason: item.ResolutionReason, At: item.ResolvedAt,
			}
		}
		return out
	}
	out.From = party(item.FromPeerID, item.FromName, look)
	out.To = &human
	out.Unread = item.ReadAt == ""
	switch item.Kind {
	case "ask":
		out.Kind = "ask"
		out.ThreadID = item.CorrelationID
		out.State = askState(item, look)
		if item.RepliedAt != "" {
			var option *string
			if item.ReplyOptionID != "" {
				o := item.ReplyOptionID
				option = &o
			}
			out.Answer = &Answer{Text: item.ReplyText, OptionID: option, Surface: Surface(item.ReplySurface), At: item.RepliedAt}
		}
		out.QuestionKind, out.QuestionScope, out.Options = question(item.Question)
	case "broadcast":
		out.Kind = "notice"
	default: // notify, and an agent's answer to the human's ask
		out.Kind = "message"
		if item.CorrelationID != "" {
			out.ThreadID = item.CorrelationID
		}
		if item.Resolution == "resolved" {
			out.State = "resolved"
		}
	}
	if item.Resolution != "" {
		out.Resolution = &Resolution{
			State: item.Resolution, By: item.ResolvedBy, ByName: ResolverName(item, look),
			Reason: item.ResolutionReason, At: item.ResolvedAt,
		}
	}
	return out
}

// The human's own mail's states: it went out, then its agent read it.
const (
	MailSent = "sent"
	MailRead = "read"
)

// sendState is the human's own send's state: its recorded outcome (answered,
// declined, withdrawn, expired, closed, lost), else what the tracker says
// (open, or a close whose outcome is still being written), else lost: the
// daemon no longer holds it, and the startup sweep records that.
func sendState(item *state.InboxItem, look Lookup) string {
	if item.Resolution != "" {
		return item.Resolution
	}
	if live := look.SendState(item); live != "" {
		return live
	}
	return "lost"
}

// askState is an ask's state: open while the human can answer it, answered
// once they did, else how it closed without them.
func askState(item *state.InboxItem, look Lookup) string {
	switch {
	case item.RepliedAt != "":
		return "answered"
	case item.Resolution != "":
		return item.Resolution
	case look.OpenAsk(item):
		return "open"
	}
	return "closed"
}

func question(q map[string]any) (kind, scope string, options []Option) {
	if q == nil {
		return "text", "", nil
	}
	kind, _ = q["kind"].(string)
	scope, _ = q["scope"].(string)
	if kind == "" {
		kind = "text"
	}
	raw, _ := q["options"].([]any)
	for _, r := range raw {
		o, _ := r.(map[string]any)
		id, _ := o["id"].(string)
		if id == "" {
			continue
		}
		title, _ := o["title"].(string)
		if title == "" {
			title = id
		}
		description, _ := o["description"].(string)
		options = append(options, Option{ID: id, Title: title, Description: description})
	}
	return kind, scope, options
}

func party(id, recorded string, look Lookup) Party {
	if name, role, ok := look.Peer(id); ok {
		return Party{PeerID: id, Name: name, Role: role, Label: look.Label(id)}
	}
	return Party{PeerID: id, Name: recorded, Label: look.Label(id)}
}

func peerName(peer string, item *state.InboxItem, look Lookup) string {
	if name, _, ok := look.Peer(peer); ok {
		return name
	}
	switch peer {
	case item.FromPeerID:
		return item.FromName
	case item.ToPeerID:
		return item.ToName
	}
	// An agent with no name recorded has none, never its id: surfaces say
	// "an agent" (on remote.machine for one on another machine).
	return ""
}

// ResolverName is how surfaces name who closed an item: the operator, its
// sender, or the peer that did ("" for the daemon's own closes).
func ResolverName(item *state.InboxItem, look Lookup) string {
	switch item.ResolvedBy {
	case "", "daemon":
		return ""
	case "operator":
		return "operator"
	case item.FromPeerID:
		if name, _, ok := look.Peer(item.FromPeerID); ok {
			return name
		}
		return item.FromName
	}
	if name, _, ok := look.Peer(item.ResolvedBy); ok {
		return name
	}
	return ""
}

// OpenAsks projects the human's open asks (Inbox.OpenAsks) for open_asks,
// each in its conversation.
func OpenAsks(items []state.InboxItem, place map[string]string, look Lookup) []OpenAsk {
	out := make([]OpenAsk, 0, len(items))
	for i := range items {
		it := &items[i]
		kind, scope, _ := question(it.Question)
		peer := place[it.ID]
		if peer == "" {
			peer = it.FromPeerID
		}
		out = append(out, OpenAsk{
			ID: it.ID, Peer: peer, PeerName: peerName(peer, it, look), PeerLabel: look.Label(peer),
			CorrelationID: it.CorrelationID, Excerpt: Excerpt(it.Text), CreatedAt: it.CreatedAt, QuestionKind: kind,
			QuestionScope: scope,
		})
	}
	return out
}
