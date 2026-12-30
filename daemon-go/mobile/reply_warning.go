package mobile

import (
	"log"
	"sync"
	"time"
)

// replayWindow is how long the daemon answers a repeated reply with its
// first outcome (hub/reply_once.go); after it, a repeat is a new reply.
const replayWindow = 10 * time.Minute

// replyWarnings posts a reply's delivery warning (#1435) once per outcome. A
// repeat of the reply (a redelivered update or envelope) gets the daemon's
// first outcome back, warning included, marked duplicate (#1445): it is
// skipped when this bridge showed that outcome's warning, known by its
// sent_item. Anything else is shown: a fresh outcome, a replay whose first
// result was lost, and an outcome without a sent_item. The memory is the
// bridge's, so after a restart a replay may post it again, never drop it.
type replyWarnings struct {
	mu    sync.Mutex
	shown map[string]time.Time // sent_item → when its warning was shown
}

// post calls send with result's warning unless it is a replay of an outcome
// whose warning was shown within the replay window. A failed post is
// logged, never a failed reply, and is tried again by the next replay.
func (r *replyWarnings) post(result map[string]any, surface string, send func(string) error) {
	warning, item := textField(result, "warning"), textField(result, "sent_item")
	if warning == "" {
		return
	}
	now := time.Now()
	r.mu.Lock()
	for k, at := range r.shown {
		if now.Sub(at) > replayWindow {
			delete(r.shown, k)
		}
	}
	_, shown := r.shown[item]
	r.mu.Unlock()
	if shown && item != "" && result["duplicate"] == true {
		return
	}
	if err := send(warning); err != nil {
		log.Printf("%s: post a reply's warning: %v", surface, err)
		return
	}
	if item != "" {
		r.mu.Lock()
		if r.shown == nil {
			r.shown = map[string]time.Time{}
		}
		r.shown[item] = now
		r.mu.Unlock()
	}
}
