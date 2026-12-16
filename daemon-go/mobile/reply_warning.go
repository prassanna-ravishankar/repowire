package mobile

import "sync"

// replyWarnings decides whether a reply's delivery warning is posted. A
// replayed reply (the daemon's result says duplicate) carries the first
// outcome's warning, which was posted then, unless this process sent that
// reply and never saw its result (a timeout): only then is it owed. After a
// restart nothing is owed, so a redelivered update doesn't post it again
// (#1445). Keys are the reply's own message ref on its surface.
type replyWarnings struct {
	mu      sync.Mutex
	awaited map[string]bool
}

// sending marks ref as sent with no result seen yet, reporting whether an
// earlier attempt from this process was still waiting for its result.
func (r *replyWarnings) sending(ref string) bool {
	if ref == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	was := r.awaited[ref]
	if r.awaited == nil || len(r.awaited) > 512 {
		r.awaited = map[string]bool{}
	}
	r.awaited[ref] = true
	return was
}

// seen clears ref once its result came back.
func (r *replyWarnings) seen(ref string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.awaited, ref)
}

// owed reports whether result's warning should be posted, given what
// sending reported for its attempt.
func owedWarning(result map[string]any, unseen bool) bool {
	return result["duplicate"] != true || unseen
}
