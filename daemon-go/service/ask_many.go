package service

// In-memory ask-many fanout tracking. Parent anchors are never delivered;
// children are normal AskTracker rows with ParentID set. Mirrors the Python
// AskManyTracker: no timers, no persistence, timeout is derived lazily at read.
//
// A parent lives as long as the asks it fans out to (AskTracker.TTL): past
// that its children are evicted, so its status could only report them failed.
// Expired parents are dropped when the next one is created (#666), and read
// as not found meanwhile.

import (
	"context"
	"sync"
	"time"
)

const (
	DefaultAskManyTimeoutSeconds = 300
	MaxAskManyPeers              = 50
)

type AskManyChild struct {
	PeerName      string
	CorrelationID *string
	PeerID        *string
	DeliveryError *string
}

type AskManyParent struct {
	ParentID       string
	FromPeerName   string
	Text           string
	Children       []AskManyChild
	CreatedAt      time.Time
	TimeoutSeconds int
}

type AskManyTracker struct {
	mu      sync.Mutex
	asks    *AskTracker
	parents map[string]*AskManyParent
}

func NewAskManyTracker(asks *AskTracker) *AskManyTracker {
	return &AskManyTracker{asks: asks, parents: map[string]*AskManyParent{}}
}

func (t *AskManyTracker) Create(fromPeerName, text string, timeoutSeconds int) *AskManyParent {
	if timeoutSeconds <= 0 {
		timeoutSeconds = DefaultAskManyTimeoutSeconds
	}
	now := time.Now().UTC()
	parent := &AskManyParent{
		ParentID:       "askm-" + hex8(),
		FromPeerName:   fromPeerName,
		Text:           text,
		CreatedAt:      now,
		TimeoutSeconds: timeoutSeconds,
	}
	t.mu.Lock()
	for id, p := range t.parents {
		if t.expired(p, now) {
			delete(t.parents, id)
		}
	}
	t.parents[parent.ParentID] = parent
	t.mu.Unlock()
	return parent
}

// expired reports whether parent has outlived the asks it fanned out to.
func (t *AskManyTracker) expired(parent *AskManyParent, now time.Time) bool {
	return t.asks != nil && !now.Before(parent.CreatedAt.Add(t.asks.TTL()))
}

func (t *AskManyTracker) AddChild(parentID string, child AskManyChild) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if parent := t.parents[parentID]; parent != nil {
		parent.Children = append(parent.Children, child)
	}
}

// Exists reports whether parentID is a fan-out still open to status, with
// no other effect.
func (t *AskManyTracker) Exists(parentID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	parent := t.parents[parentID]
	return parent != nil && !t.expired(parent, time.Now().UTC())
}

func (t *AskManyTracker) Status(ctx context.Context, parentID string, now time.Time) (map[string]any, bool) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	t.mu.Lock()
	parent := t.parents[parentID]
	if parent == nil || t.expired(parent, now) {
		t.mu.Unlock()
		return nil, false
	}
	cp := *parent
	cp.Children = append([]AskManyChild(nil), parent.Children...)
	t.mu.Unlock()

	counts := map[string]int{"acked": 0, "replied": 0, "pending": 0, "failed": 0}
	children := make([]map[string]any, 0, len(cp.Children))
	// One undelivered check for every child, not one per child.
	var cids []string
	for _, child := range cp.Children {
		if child.CorrelationID != nil {
			cids = append(cids, *child.CorrelationID)
		}
	}
	t.asks.NoteUndelivered(ctx, cids...)
	for _, child := range cp.Children {
		var ask *Ask
		if child.CorrelationID != nil {
			if got, ok := t.asks.Get(*child.CorrelationID); ok {
				ask = got
			}
		}
		status := askManyChildStatus(ask)
		counts[status]++
		var reply, closeReason, undelivered any
		if ask != nil {
			reply = ask.ReplyText
			closeReason = ask.CloseReason
			// Still pending, and open to a late reply: the warning only says
			// its copy never reached the agent (#1470).
			if reason := ask.undeliveredReason(); reason != "" {
				undelivered = reason
				counts["undelivered"]++
			}
		}
		children = append(children, map[string]any{
			"peer":           child.PeerName,
			"peer_id":        child.PeerID,
			"correlation_id": child.CorrelationID,
			"status":         status,
			"reply":          reply,
			"close_reason":   closeReason,
			"undelivered":    undelivered,
			"error":          child.DeliveryError,
		})
	}

	deadline := cp.CreatedAt.Add(time.Duration(cp.TimeoutSeconds) * time.Second)
	anyOpen := counts["pending"] > 0
	timedOut := anyOpen && !now.Before(deadline)
	state := "pending"
	if !anyOpen {
		state = "complete"
	} else if timedOut {
		state = "partial"
	}
	return map[string]any{
		"parent_id":  cp.ParentID,
		"from_peer":  cp.FromPeerName,
		"text":       cp.Text,
		"created_at": cp.CreatedAt.Format(time.RFC3339Nano),
		"deadline":   deadline.Format(time.RFC3339Nano),
		"state":      state,
		"timed_out":  timedOut,
		"rollup": map[string]int{
			"total":   len(cp.Children),
			"acked":   counts["acked"],
			"replied": counts["replied"],
			"pending": counts["pending"],
			"failed":  counts["failed"],
			// Pending children whose copy never reached their agent (#1470).
			"undelivered": counts["undelivered"],
		},
		"children": children,
	}, true
}

func askManyChildStatus(ask *Ask) string {
	if ask == nil {
		return "failed"
	}
	if !ask.Closed {
		return "pending"
	}
	if ask.CloseReason == "send_failed" || ask.CloseReason == "declined" || ask.CloseReason == CloseUndelivered {
		return "failed"
	}
	if ask.ReplyText != nil {
		return "replied"
	}
	return "acked"
}
