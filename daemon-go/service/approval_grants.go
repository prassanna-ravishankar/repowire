package service

import (
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

// A tool-permission question may offer AllowSessionOption beside its allow:
// "Allow <Tool> for this session". The human's answer leaves a grant, and
// the agent's next approval for that tool in that session is allowed at once
// (recorded, never silent). The grant is the daemon's; a hook stays a fresh
// process with no state.
const (
	AllowOption        = "allow"
	AllowSessionOption = "allow_session"
)

// ApprovalGrant lets one session of one agent run one tool without asking.
type ApprovalGrant struct {
	ID         string `json:"id"`
	PeerID     string `json:"peer_id"`
	SessionID  string `json:"session_id"`
	Tool       string `json:"tool"`
	GrantedAt  string `json:"granted_at"`
	GrantedVia string `json:"granted_via"`
}

// GrantKey names what a grant covers: one peer (by peer id), one of its
// sessions, one tool.
type GrantKey struct{ Peer, Session, Tool string }

// ApprovalGrants is in memory only: a daemon restart, or a new session,
// asks again, which is the safe way to lose one. The zero value is ready.
type ApprovalGrants struct {
	mu    sync.Mutex
	byKey map[GrantKey]ApprovalGrant
	// intents holds a human's allow_session answer, by correlation id,
	// until the blocked question that asked it turns it into a grant.
	intents map[string]string
}

func (g *ApprovalGrants) Find(key GrantKey) (ApprovalGrant, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	grant, ok := g.byKey[key]
	return grant, ok
}

// Intend records that the human answered cid with allow_session, through via.
func (g *ApprovalGrants) Intend(cid, via string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.intents == nil {
		g.intents = map[string]string{}
	}
	g.intents[cid] = via
}

// Take returns and forgets cid's intent: whether a human chose it, and how.
func (g *ApprovalGrants) Take(cid string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	via, ok := g.intents[cid]
	delete(g.intents, cid)
	return via, ok
}

func (g *ApprovalGrants) Add(key GrantKey, via string) ApprovalGrant {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byKey == nil {
		g.byKey = map[GrantKey]ApprovalGrant{}
	}
	grant := ApprovalGrant{
		ID: "grant-" + uuid.NewString()[:8], PeerID: key.Peer, SessionID: key.Session, Tool: key.Tool,
		GrantedAt: time.Now().UTC().Format(time.RFC3339), GrantedVia: via,
	}
	g.byKey[key] = grant
	return grant
}

// List returns peer's grants, oldest first.
func (g *ApprovalGrants) List(peer string) []ApprovalGrant {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []ApprovalGrant{}
	for key, grant := range g.byKey {
		if key.Peer == peer {
			out = append(out, grant)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GrantedAt < out[j].GrantedAt })
	return out
}

// Revoke removes peer's grant id; false when it has none by that id.
func (g *ApprovalGrants) Revoke(peer, id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, grant := range g.byKey {
		if key.Peer == peer && grant.ID == id {
			delete(g.byKey, key)
			return true
		}
	}
	return false
}
