package mobile

import (
	"log"
	"sync"
	"time"
)

// replayWindow is how long the daemon answers a repeated reply with its
// first outcome (hub/reply_once.go); after it, a repeat is a new reply.
const replayWindow = 10 * time.Minute

// replyWarnings posts a reply's delivery warning (#1435) once per reply. A
// repeat of the reply (a redelivered update or envelope) gets the daemon's
// first outcome back, warning included (#1445); it is posted again only if
// this bridge never showed it, as when the first attempt's result was lost.
// The memory is the bridge's: after a restart a replay may post it again,
// never drop it. Keys are the reply's own message ref on the surface; a
// repeat the daemon sent anew (past its replay window, or after its restart)
// is a fresh outcome, not a duplicate, and shows its own warning.
type replyWarnings struct {
	mu    sync.Mutex
	shown map[string]time.Time
}

// post calls send with result's warning unless result is a replay
// (duplicate) whose warning was shown within the replay window: a fresh
// outcome always shows its own. A failed post is logged, never a failed reply, and is
// tried again by the next replay.
func (r *replyWarnings) post(ref string, result map[string]any, surface string, send func(string) error) {
	warning := textField(result, "warning")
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
	_, shown := r.shown[ref]
	r.mu.Unlock()
	if shown && ref != "" && result["duplicate"] == true {
		return // a replay of an outcome already shown
	}
	if err := send(warning); err != nil {
		log.Printf("%s: post a reply's warning: %v", surface, err)
		return
	}
	if ref != "" {
		r.mu.Lock()
		if r.shown == nil {
			r.shown = map[string]time.Time{}
		}
		r.shown[ref] = now
		r.mu.Unlock()
	}
}
