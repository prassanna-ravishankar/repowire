package hub

// The summary line under an agent's turn in Simplified ("Worked 3m · 6 tools
// · 1 subagent"). A Direct page's agent items are placed in the turns of the
// agent's runtime transcript, the same history its Expanded view reads, so
// the line and Expanded's turn header count the same calls. Transcripts are
// cached by file and parsed only where they grew.

import (
	"context"
	"sort"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service/conversation"
)

// agentTurn is one assistant turn of a transcript and the window of mail it
// covers: from its prompt to the next prompt, or for a finished turn to a
// minute after its end if that is sooner.
type agentTurn struct {
	turn       *historyTurn
	start, end time.Time // the window; end is zero for a running last turn
	startedAt  string
	running    bool
}

// withTurns sets Turn on the last item the agent sent in each of its turns.
// An agent this daemon has no transcript for (on another machine, or of a
// runtime without local history) is left as it is.
func (h *Hub) withTurns(ctx context.Context, peerID string, items []conversation.Item) {
	if h.reg == nil {
		return
	}
	peer, ok := h.reg.GetPeer(proto.PeerID(peerID))
	if !ok || peer == nil {
		return
	}
	sent := []int{}
	for i := range items {
		if items[i].From.PeerID == peerID {
			sent = append(sent, i)
		}
	}
	if len(sent) == 0 {
		return
	}
	history := loadHistory(peer, h.peerBinding(ctx, peer, ""), "")
	turns := agentTurns(history.Turns, peer.TurnState == proto.TurnWorking)
	if len(turns) == 0 {
		return
	}
	// The last item of each turn, by when it was sent.
	last := map[*agentTurn]int{}
	for _, i := range sent {
		at, err := time.Parse(time.RFC3339Nano, items[i].CreatedAt)
		if err != nil {
			continue
		}
		t := turnAt(turns, at)
		if t == nil {
			continue
		}
		if j, ok := last[t]; !ok || items[i].CreatedAt >= items[j].CreatedAt {
			last[t] = i
		}
	}
	for t, i := range last {
		items[i].Turn = t.summary()
	}
}

// agentTurns are the assistant turns of a transcript, oldest first, each with
// its prompt's time. The newest is running while any of its calls runs, or
// while the agent says it is working and no prompt came after it.
func agentTurns(history []historyTurn, working bool) []*agentTurn {
	turns := make([]historyTurn, len(history))
	copy(turns, history)
	sort.SliceStable(turns, func(i, j int) bool { return historyKey(turns[i]) < historyKey(turns[j]) })
	var out []*agentTurn
	var prompt time.Time
	promptAt := ""
	for i := range turns {
		t := &turns[i]
		at, _ := time.Parse(time.RFC3339Nano, t.Timestamp)
		if t.Role == "user" {
			if n := len(out); n > 0 && out[n-1].end.IsZero() {
				out[n-1].end = at
			}
			prompt, promptAt = at, t.Timestamp
			continue
		}
		a := &agentTurn{turn: t, start: prompt, startedAt: promptAt}
		if promptAt == "" {
			a.startedAt = firstCallStart(t)
			a.start, _ = time.Parse(time.RFC3339Nano, a.startedAt)
		}
		if n := len(out); n > 0 && out[n-1].end.IsZero() {
			out[n-1].end = a.start
		}
		for _, call := range t.ToolCalls {
			if call.Status == toolRunning {
				a.running = true
			}
		}
		out = append(out, a)
		prompt, promptAt = time.Time{}, ""
	}
	if n := len(out); n > 0 && out[n-1].end.IsZero() && working {
		out[n-1].running = true
	}
	// A finished turn's mail was sent before its end: the window closes a
	// little after it, so mail sent later (between turns, or by a turn the
	// transcript has not written yet) is in none.
	for _, a := range out {
		if a.running {
			continue
		}
		end, err := time.Parse(time.RFC3339Nano, turnEnd(a.turn))
		if err != nil {
			continue
		}
		if closes := end.Add(turnGrace); a.end.IsZero() || closes.Before(a.end) {
			a.end = closes
		}
	}
	return out
}

// turnGrace is how long after a finished turn's last record its mail still
// counts as its own: a send's record can trail the call that made it.
const turnGrace = time.Minute

// firstCallStart is when a turn with no prompt before it began: its first
// call, else its own time.
func firstCallStart(t *historyTurn) string {
	for _, call := range t.ToolCalls {
		if call.StartedAt != "" {
			return call.StartedAt
		}
	}
	return t.Timestamp
}

// turnAt is the turn whose window holds at, or nil.
func turnAt(turns []*agentTurn, at time.Time) *agentTurn {
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if at.Before(t.start) {
			continue
		}
		if t.end.IsZero() || at.Before(t.end) {
			return t
		}
		return nil
	}
	return nil
}

// summary is the turn as an item carries it. A subagent is counted as
// Expanded counts it: a call its run is found under.
func (t *agentTurn) summary() *conversation.Turn {
	out := &conversation.Turn{SessionID: t.turn.SessionID, TurnID: t.turn.TurnID, StartedAt: t.startedAt, Tools: len(t.turn.ToolCalls)}
	calls := withSubagents(t.turn)
	if calls == nil {
		calls = t.turn.ToolCalls
	}
	for _, call := range calls {
		if call.Subagent != nil {
			out.Subagents++
		}
	}
	if !t.running {
		out.EndedAt = turnEnd(t.turn)
		out.Result = turnResult(calls)
	}
	return out
}

// turnEnd is the latest time a finished turn records: its reply or a call's end.
func turnEnd(t *historyTurn) string {
	end, endAt := time.Time{}, t.Timestamp
	consider := func(value string) {
		if at, err := time.Parse(time.RFC3339Nano, value); err == nil && at.After(end) {
			end, endAt = at, value
		}
	}
	consider(t.Timestamp)
	for _, call := range t.ToolCalls {
		consider(call.StartedAt)
		consider(call.EndedAt)
	}
	return endAt
}
