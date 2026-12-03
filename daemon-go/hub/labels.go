package hub

import (
	"context"
	"strings"
	"sync"

	"github.com/repowire/repowire/daemon-go/proto"
)

// labelMemo is one request's labels (#832): the roster is every peer the
// registry knows (not the human) and every agent on another machine the inbox
// has recorded, labelled together so a shared label falls back for both.
type labelMemo struct {
	once   sync.Once
	labels map[string]string
}

func (h *Hub) peerLabels(ctx context.Context) map[string]string {
	var roster []proto.LabelPeer
	human, _ := h.humanPeer()
	if h.reg != nil {
		for _, p := range h.reg.GetAllPeers() {
			if p.PeerID == human || p.Role == proto.RoleHuman || proto.IsInboxSurface(p) {
				continue
			}
			roster = append(roster, proto.LabelPeer{ID: string(p.PeerID), Name: string(p.DisplayName), Orchestrator: p.Role == proto.RoleOrchestrator})
		}
	}
	if h.store != nil {
		if remote, err := h.store.RemoteNames(ctx); err == nil {
			for id, name := range remote {
				ref := proto.Remote(id)
				if ref == nil {
					continue
				}
				name = strings.TrimSuffix(name, "@"+ref.Machine)
				if proto.Remote(name) != nil {
					continue // a record that kept the id, not a name
				}
				roster = append(roster, proto.LabelPeer{ID: id, Name: name, Machine: ref.Machine})
			}
		}
	}
	return proto.Labels(roster)
}

// lookup is the projection's view of live state, labels included.
func (h *Hub) lookup() convLookup { return convLookup{h: h, memo: &labelMemo{}} }

// Label is a peer's label, "" for the human, a surface, or a peer with no
// name (none of them is in the roster).
func (l convLookup) Label(id string) string {
	if id == "" {
		return ""
	}
	if l.memo == nil {
		return l.h.peerLabels(context.Background())[id]
	}
	l.memo.once.Do(func() { l.memo.labels = l.h.peerLabels(context.Background()) })
	return l.memo.labels[id]
}
