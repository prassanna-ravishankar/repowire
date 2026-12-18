package hub

import (
	"context"
	"strings"
	"sync"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

// labelMemo is one request's labels (#832), computed once.
type labelMemo struct {
	once   sync.Once
	labels map[string]proto.Label
}

// peerLabels are the labels of every peer the registry knows (but the human
// and the surfaces, which have none) and of every agent on another machine
// the inbox has recorded. Each machine's agents are labelled among
// themselves, as each daemon labels its own: an agent on another machine
// reads as that machine's daemon publishes it (remote_label), derived here
// with the same helpers from the name the inbox recorded.
//
// Known gap (#866): a label that machine fell back to on a collision among
// its own agents is reproduced only if home has recorded both of them; with
// one, home reads "Bob on desk" where desk's remote_label says
// bob-claude-code@desk. Storing remote_label with the record closes it.
func (h *Hub) peerLabels(ctx context.Context) map[string]proto.Label {
	var local []proto.LabelPeer
	human, humanName := h.humanPeer()
	humanKey := proto.LabelKey(string(humanName))
	if h.reg != nil {
		for _, p := range h.reg.GetAllPeers() {
			if p.PeerID == human || p.Role == proto.RoleHuman || proto.IsInboxSurface(p) {
				continue
			}
			title := peer.NativeName(p)
			if humanKey != "" && proto.LabelKey(title) == humanKey {
				title = "" // no agent reads as the human, by the name the human chose either
			}
			local = append(local, proto.LabelPeer{ID: string(p.PeerID), Name: string(p.DisplayName), Orchestrator: p.Role == proto.RoleOrchestrator, Title: title})
		}
	}
	out := proto.Labels(local)
	if h.store == nil {
		return out
	}
	remote, err := h.store.RemoteNames(ctx)
	if err != nil {
		return out
	}
	byMachine := map[string][]proto.LabelPeer{}
	for id, name := range remote {
		ref := proto.Remote(id)
		if ref == nil {
			continue
		}
		name = strings.TrimSuffix(name, "@"+ref.Machine)
		if proto.Remote(name) != nil {
			continue // a record that kept the id, not a name
		}
		byMachine[ref.Machine] = append(byMachine[ref.Machine], proto.LabelPeer{ID: id, Name: name})
	}
	for machine, roster := range byMachine {
		labels := proto.Labels(roster)
		for _, p := range roster {
			if label := proto.RemoteLabel(labels[p.ID], p.Name, machine); label != "" {
				out[p.ID] = proto.Label{Text: label}
			}
		}
	}
	return out
}

// lookup is the projection's view of live state, labels included.
func (h *Hub) lookup() convLookup { return convLookup{h: h, memo: &labelMemo{}} }

// Label is a peer's label, "" for the human, a surface, or a peer with no
// name (none of them is in the roster).
func (l convLookup) Label(id string) string { return l.labelOf(id).Text }

// labelOf is a peer's label with whether it fell back, for remote_label.
func (l convLookup) labelOf(id string) proto.Label {
	if id == "" {
		return proto.Label{}
	}
	if l.memo == nil {
		return l.h.peerLabels(context.Background())[id]
	}
	l.memo.once.Do(func() { l.memo.labels = l.h.peerLabels(context.Background()) })
	return l.memo.labels[id]
}
