package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/proto"
)

// BlockingQuestions asks the human one question and blocks its asker until
// the human answers or the wait ends. A tool permission ends in a denial when
// nobody answers; anything else ends timed out. The human's "allow for this
// session" leaves a grant, and a later question the grant covers is allowed
// at once, recorded. Every caller that blocks on the human comes here: the
// HTTP route for hooks (POST /questions/ask-blocking) and any transport plug
// that relays its runtime's permission requests.
type BlockingQuestions struct {
	asks   *AskTracker
	events interface {
		AddEvent(ctx context.Context, typ string, payload map[string]any) string
	}
	grants *ApprovalGrants
}

// NewBlockingQuestions wires the ask tracker, the event journal and the
// session grants the questions share.
func NewBlockingQuestions(asks *AskTracker, events interface {
	AddEvent(ctx context.Context, typ string, payload map[string]any) string
}, grants *ApprovalGrants) *BlockingQuestions {
	return &BlockingQuestions{asks: asks, events: events, grants: grants}
}

// BlockingOption is one choice offered to the human.
type BlockingOption struct {
	ID    string
	Title string
}

// BlockingQuestion is one question. Grant names what a human's allow_session
// would cover; nil when the asker can't be proven (it then allows once).
type BlockingQuestion struct {
	Prompt        string
	Options       []BlockingOption
	Scope         string // "tool_permission" or empty
	Wait          time.Duration
	CorrelationID string
	Origin        string
	From          string
	Metadata      map[string]any
	Grant         *GrantKey
}

// BlockingAnswer is how the question ended. Grant is "session" when a
// session grant allowed it or was just created.
type BlockingAnswer struct {
	CorrelationID string
	Outcome       string
	OptionID      *string
	Message       *string
	Grant         string
}

var (
	ErrPromptRequired   = errors.New("prompt is required")
	ErrNoAllowOption    = errors.New("tool_permission question requires at least one allow-capable option")
	defaultBlockingWait = 45 * time.Second
	maxBlockingWait     = 55 * time.Second
)

// Ask registers q, waits for the answer and returns it. The errors are a
// *TextTooLongError, ErrPromptRequired, ErrNoAllowOption, ErrQuiesced, or
// the tracker's own.
func (b *BlockingQuestions) Ask(ctx context.Context, q BlockingQuestion) (BlockingAnswer, error) {
	titles := make([]string, 0, len(q.Options))
	for _, o := range q.Options {
		titles = append(titles, o.Title)
	}
	if err := CheckMessage(q.Prompt, titles); err != nil {
		return BlockingAnswer{}, err
	}
	if q.Prompt == "" {
		return BlockingAnswer{}, ErrPromptRequired
	}
	if q.Scope == "tool_permission" && len(q.Options) == 0 {
		return BlockingAnswer{}, ErrNoAllowOption
	}
	wait := q.Wait
	if wait <= 0 {
		wait = defaultBlockingWait
	}
	if wait > maxBlockingWait {
		wait = maxBlockingWait
	}
	cid := q.CorrelationID
	if cid == "" {
		cid = "ask-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	}
	from := q.From
	if from == "" {
		from = "external"
	}
	// A grant this session already holds allows it at once, recorded.
	grantable := q.Scope == "tool_permission" && q.Grant != nil
	if grantable {
		if grant, ok := b.grants.Find(*q.Grant); ok {
			b.events.AddEvent(ctx, "approval_granted", map[string]any{
				"from": from, "peer_id": q.Grant.Peer, "tool": q.Grant.Tool, "session_id": q.Grant.Session, "grant_id": grant.ID,
				"correlation_id": cid, "text": q.Prompt,
			})
			allow, message := AllowOption, "allowed for this session"
			return BlockingAnswer{CorrelationID: cid, Outcome: "answered", OptionID: &allow, Message: &message, Grant: "session"}, nil
		}
	}
	options := make([]any, 0, len(q.Options))
	for _, option := range q.Options {
		options = append(options, map[string]any{"id": option.ID, "title": option.Title})
	}
	// No answer is a timeout, whatever the scope: a tool permission's caller
	// refuses anything but allow, so it still fails closed, and nothing
	// records a person's denial that never happened (#1278).
	outcome := "timed_out"
	timeoutMessage := "blocking question timed out"
	question := map[string]any{"kind": "choice", "prompt": q.Prompt, "options": options, "blocking": true, "timeout_seconds": wait.Seconds(), "default_answer": map[string]any{"outcome": outcome, "message": timeoutMessage}, "scope": q.Scope, "metadata": q.Metadata}
	registered, err := b.asks.Register(ctx, RegisterAskParams{FromPeerID: proto.PeerID(from), FromPeerName: proto.DisplayName(from), ToPeerID: proto.PeerID("__repowire_control__"), ToPeerName: proto.DisplayName("human"), Text: q.Prompt, CorrelationID: cid, Question: question, SkipHistory: true})
	if err != nil {
		return BlockingAnswer{}, err
	}
	event := map[string]any{"from": from, "to": "human", "from_peer_id": from, "to_peer_id": "__repowire_control__", "text": q.Prompt, "correlation_id": registered, "question": question}
	if q.Origin != "" {
		event["origin"] = q.Origin
	}
	b.events.AddEvent(ctx, "ask", event)
	message := timeoutMessage
	answer, err := b.asks.WaitForAnswer(ctx, registered, wait, &Answer{Outcome: outcome, Message: &message})
	via, intended := b.grants.Take(registered)
	if err != nil {
		return BlockingAnswer{}, err
	}
	out := BlockingAnswer{CorrelationID: registered, Outcome: answer.Outcome, OptionID: answer.OptionID, Message: answer.Message}
	// The human's allow_session: a grant for this session, and an allow now,
	// so a caller that only knows "allow" still runs the tool.
	if answer.Outcome == "answered" && answer.OptionID != nil && *answer.OptionID == AllowSessionOption {
		allow := AllowOption
		out.OptionID = &allow
		if intended && grantable {
			grant := b.grants.Add(*q.Grant, via)
			out.Grant = "session"
			b.events.AddEvent(ctx, "approval_grant_created", map[string]any{
				"peer_id": q.Grant.Peer, "tool": q.Grant.Tool, "session_id": q.Grant.Session, "grant_id": grant.ID, "granted_via": via,
				"correlation_id": registered,
			})
		}
	}
	return out, nil
}
