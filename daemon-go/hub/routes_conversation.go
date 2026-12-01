package hub

// The human's conversations (#740, chat-activity-gateway section 2a): the
// read side over the projection in service/conversation. GET /conversation
// is one conversation (or every agent's, peer=*) at a zoom level, with the
// open asks; GET /conversations is the "Talking to" picker.

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

const (
	conversationPageDefault = 50
	conversationPageMax     = 200
)

func (h *Hub) registerConversationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /conversation", h.requireAuth(h.handleConversation))
	mux.HandleFunc("GET /conversations", h.requireAuth(h.handleConversations))
}

// convLookup answers what only live state knows, for the projection.
type convLookup struct{ h *Hub }

func (l convLookup) Human() string {
	human, _ := l.h.humanPeer()
	return string(human)
}

func (l convLookup) Peer(id string) (string, string, bool) {
	if id == "" {
		return "", "", false
	}
	if p, ok := l.h.ask.reg.GetPeer(proto.PeerID(id)); ok {
		return string(p.DisplayName), string(p.Role), true
	}
	if l.h.reg != nil {
		if m, ok := l.h.reg.GetMapping(proto.PeerID(id)); ok {
			return string(m.DisplayName), string(m.Role), true
		}
	}
	return "", "", false
}

func (l convLookup) OpenAsk(item *state.InboxItem) bool { return l.h.inbox.Answerable(item) }

// ConversationResponse is GET /conversation.
type ConversationResponse struct {
	Peer     string                 `json:"peer"`
	Zoom     string                 `json:"zoom"`
	Items    []conversation.Item    `json:"items"`
	Older    *string                `json:"older"`
	OpenAsks []conversation.OpenAsk `json:"open_asks"`
}

func (h *Hub) handleConversation(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	q := r.URL.Query()
	result, err := h.conversation(r.Context(), q.Get("peer"), q.Get("zoom"), q.Get("before"), q.Get("around"), q.Get("types"), pageLimit(queryLimit(r.URL.Query(), conversationPageDefault), conversationPageDefault, conversationPageMax))
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// conversationPeer resolves the peer parameter: "*" for every agent, else a
// peer id or name the daemon knows.
func (h *Hub) conversationPeer(raw string) (string, error) {
	switch raw {
	case "":
		return "", routeErr(http.StatusBadRequest, "peer is required: a peer id or name, or * for every agent")
	case conversation.AllPeers:
		return conversation.AllPeers, nil
	}
	if p := h.senderPeer(&raw); p != nil {
		return string(p.PeerID), nil
	}
	if h.reg != nil {
		if _, ok := h.reg.GetMapping(proto.PeerID(raw)); ok {
			return raw, nil
		}
	}
	return "", routeErr(http.StatusNotFound, "no peer "+raw)
}

func (h *Hub) conversation(ctx context.Context, rawPeer, zoom, before, around, types string, limit int) (ConversationResponse, error) {
	if zoom == "" {
		zoom = conversation.ZoomDirect
	}
	switch zoom {
	case conversation.ZoomDirect, conversation.ZoomChatter, conversation.ZoomAll:
	default:
		return ConversationResponse{}, routeErr(http.StatusBadRequest, "zoom is direct, chatter or all")
	}
	if before != "" && around != "" {
		return ConversationResponse{}, routeErr(http.StatusBadRequest, "before or around, not both")
	}
	typeSet, err := conversationTypes(types, zoom)
	if err != nil {
		return ConversationResponse{}, err
	}
	peer, err := h.conversationPeer(rawPeer)
	if err != nil {
		return ConversationResponse{}, err
	}
	filter := peer
	if peer == conversation.AllPeers {
		filter = ""
	}
	look := convLookup{h}
	var cursor *state.PageCursor
	if before != "" {
		c, err := decodeCursor(before)
		if err != nil {
			return ConversationResponse{}, err
		}
		cursor = &c
	}

	var items []conversation.Item
	var older *string
	if zoom == conversation.ZoomAll {
		items, older, err = h.allPage(ctx, peer, filter, cursor, around, limit, typeSet, look)
	} else {
		if around != "" {
			items, older, err = h.conversationAround(ctx, peer, filter, around, limit, look)
		} else {
			items, older, err = h.directPage(ctx, peer, filter, cursor, limit, look)
		}
		if err == nil && zoom == conversation.ZoomChatter {
			upper := ""
			if cursor != nil {
				upper = cursor.At
			}
			items, err = h.chatter(ctx, items, older != nil, upper, look)
		}
	}
	if err != nil {
		return ConversationResponse{}, err
	}
	open, err := h.inbox.OpenAsks(ctx)
	if err != nil {
		return ConversationResponse{}, err
	}
	if items == nil {
		items = []conversation.Item{}
	}
	return ConversationResponse{Peer: peer, Zoom: zoom, Items: items, Older: older, OpenAsks: conversation.OpenAsks(open, look)}, nil
}

// conversationTypes reads the types filter: all zoom only, known types only.
func conversationTypes(raw, zoom string) (map[string]bool, error) {
	if raw == "" {
		return nil, nil
	}
	if zoom != conversation.ZoomAll {
		return nil, routeErr(http.StatusBadRequest, "types filters the all zoom")
	}
	known := map[string]bool{"message": true, "ask_flow": true, "delivery": true, "peer": true, "system": true, "turn": true}
	set := map[string]bool{}
	for _, t := range strings.Split(raw, ",") {
		t = strings.TrimSpace(t)
		if !known[t] {
			return nil, routeErr(http.StatusBadRequest, "unknown type "+t+": message, ask_flow, delivery, peer, system or turn")
		}
		set[t] = true
	}
	return set, nil
}

// directPage is the newest Direct page, or the one before cursor.
func (h *Hub) directPage(ctx context.Context, peer, filter string, cursor *state.PageCursor, limit int, look conversation.Lookup) ([]conversation.Item, *string, error) {
	raw, err := h.store.ConversationInbox(ctx, state.ConversationPage{Peer: filter, Before: cursor, Limit: limit + 1})
	if err != nil {
		return nil, nil, err
	}
	var older *string
	if len(raw) > limit {
		raw = raw[:limit]
		c := encodeCursor(state.PageCursor{At: raw[limit-1].CreatedAt, ID: raw[limit-1].ID})
		older = &c
	}
	items, err := h.projectDirect(ctx, raw, peer, look)
	return items, older, err
}

// chatter adds to a Direct page what its items set off: linked peer messages
// (up to three hops) and ask stages. Linked items outside the page's window
// (before its oldest Direct item when an older page exists, or from the
// next page's start on) are left to the page they fall in.
func (h *Hub) chatter(ctx context.Context, direct []conversation.Item, hasOlder bool, upper string, look conversation.Lookup) ([]conversation.Item, error) {
	if len(direct) == 0 {
		return direct, nil
	}
	l := conversation.LinkSeed(direct)
	var msgs []state.PeerMessage
	seen := map[string]bool{}
	for hop := 0; hop < 3; hop++ {
		found, err := h.store.PeerMessagesLinked(ctx, l.Keys())
		if err != nil {
			return nil, err
		}
		for _, m := range found {
			if !seen[m.ID] {
				seen[m.ID] = true
				msgs = append(msgs, m)
			}
		}
		if !l.Link(found) {
			break
		}
	}
	traces, err := h.store.TracesOf(ctx, l.Keys())
	if err != nil {
		return nil, err
	}
	lower := ""
	if hasOlder {
		lower = direct[0].CreatedAt
	}
	merged := conversation.Chatter(direct, l, msgs, traces, look)
	out := merged[:0]
	for _, it := range merged {
		if it.Source != "inbox" && (it.CreatedAt < lower || (upper != "" && it.CreatedAt >= upper)) {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

// allPage is everything about the peer, merged by time: the human's items,
// peer messages, trace stages and journal events, newest page first (or the
// page before cursor, or the page ending at item around).
func (h *Hub) allPage(ctx context.Context, peer, filter string, cursor *state.PageCursor, around string, limit int, types map[string]bool, look conversation.Lookup) ([]conversation.Item, *string, error) {
	if around != "" {
		at, err := h.itemTime(ctx, around)
		if err != nil {
			return nil, nil, err
		}
		// The page ending at the item: it and what came before.
		cursor = &state.PageCursor{At: at, ID: around + "\uffff"}
	}
	want := func(t string) bool { return len(types) == 0 || types[t] }
	n := limit + 1
	var all []conversation.Item
	if want("message") {
		raw, err := h.store.ConversationInbox(ctx, state.ConversationPage{Peer: filter, Before: cursor, Limit: n})
		if err != nil {
			return nil, nil, err
		}
		direct, err := h.projectDirect(ctx, raw, peer, look)
		if err != nil {
			return nil, nil, err
		}
		all = append(all, direct...)
		msgs, err := h.store.PeerMessagesAbout(ctx, filter, cursor, n)
		if err != nil {
			return nil, nil, err
		}
		for i := range msgs {
			all = append(all, conversation.MessageItem(&msgs[i], look))
		}
	}
	if want("ask_flow") || want("delivery") {
		traces, err := h.store.TracesAbout(ctx, filter, cursor, n)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range traces {
			all = append(all, conversation.TraceItem(t, look))
		}
	}
	var eventTypes []string
	for typ, class := range conversation.EventTypes {
		if want(class) {
			eventTypes = append(eventTypes, typ)
		}
	}
	sort.Strings(eventTypes)
	events, err := h.store.EventsAbout(ctx, filter, eventTypes, cursor, n)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range events {
		if it, ok := conversation.EventItem(e); ok {
			all = append(all, it)
		}
	}
	all = conversation.FilterTypes(all, types)
	conversation.SortOldestFirst(all)
	var older *string
	if len(all) > limit {
		all = all[len(all)-limit:]
		c := encodeCursor(state.PageCursor{At: all[0].CreatedAt, ID: all[0].ID})
		older = &c
	}
	if peer != conversation.AllPeers {
		name, _, _ := look.Peer(peer)
		for i := range all {
			if all[i].Source != "inbox" {
				all[i].Peer, all[i].PeerName = peer, name
			}
		}
	}
	conversation.AnchorAll(all, "")
	if around != "" && (len(all) == 0 || all[len(all)-1].ID != around) {
		return nil, nil, routeErr(http.StatusNotFound, "item "+around+" is not in this conversation at all")
	}
	return all, older, nil
}

// itemTime is when an inbox item or peer message was made; 404 for anything
// else (an activity item's page is reached through its direct_anchor).
func (h *Hub) itemTime(ctx context.Context, id string) (string, error) {
	switch {
	case strings.HasPrefix(id, "inb-"):
		if it, err := h.inbox.Get(ctx, id); err != nil {
			return "", err
		} else if it != nil {
			return it.CreatedAt, nil
		}
	case strings.HasPrefix(id, "msg-"):
		if m, err := h.store.PeerMessage(ctx, id); err != nil {
			return "", err
		} else if m != nil {
			return m.CreatedAt, nil
		}
	}
	return "", routeErr(http.StatusNotFound, "no item "+id+" to page around")
}

// projectDirect projects raw (newest first) into Direct items oldest first,
// keeping those whose conversation is peer (all of them for "*"). Answers
// are placed under the human's asks they answer, loaded when not in raw.
func (h *Hub) projectDirect(ctx context.Context, raw []state.InboxItem, peer string, look conversation.Lookup) ([]conversation.Item, error) {
	have := map[string]bool{}
	var cids []string
	for _, it := range raw {
		if it.Direction == state.InboxOut {
			have[it.CorrelationID] = true
		}
	}
	for _, it := range raw {
		if it.Direction == state.InboxIn && it.Kind == "answer" && it.CorrelationID != "" && !have[it.CorrelationID] {
			have[it.CorrelationID] = true
			cids = append(cids, it.CorrelationID)
		}
	}
	roots, err := h.store.InboxOutAsks(ctx, cids)
	if err != nil {
		return nil, err
	}
	projected := conversation.Direct(append(append([]state.InboxItem{}, raw...), roots...), look)[:len(raw)]
	out := make([]conversation.Item, 0, len(projected))
	for i := len(projected) - 1; i >= 0; i-- { // newest first in, oldest first out
		if peer == conversation.AllPeers || projected[i].Peer == peer {
			out = append(out, projected[i])
		}
	}
	return out, nil
}

// conversationAround is a page centred on item id: up to half the limit
// before it, the item, and the rest after it. 404 when the item is not in
// this conversation.
func (h *Hub) conversationAround(ctx context.Context, peer, filter, id string, limit int, look conversation.Lookup) ([]conversation.Item, *string, error) {
	center, err := h.inbox.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if center == nil {
		return nil, nil, routeErr(http.StatusNotFound, "no item "+id)
	}
	at := state.PageCursor{At: center.CreatedAt, ID: center.ID}
	half := max(limit/2, 1)
	olderRaw, err := h.store.ConversationInbox(ctx, state.ConversationPage{Peer: filter, Before: &at, Limit: half + 1})
	if err != nil {
		return nil, nil, err
	}
	var older *string
	if len(olderRaw) > half {
		olderRaw = olderRaw[:half]
		c := encodeCursor(state.PageCursor{At: olderRaw[half-1].CreatedAt, ID: olderRaw[half-1].ID})
		older = &c
	}
	newerRaw, err := h.store.ConversationInbox(ctx, state.ConversationPage{Peer: filter, After: &at, Limit: max(limit-half-1, 0)})
	if err != nil {
		return nil, nil, err
	}
	// One newest-first slice: newer (reversed), the center, older.
	raw := make([]state.InboxItem, 0, len(newerRaw)+1+len(olderRaw))
	for i := len(newerRaw) - 1; i >= 0; i-- {
		raw = append(raw, newerRaw[i])
	}
	raw = append(raw, *center)
	raw = append(raw, olderRaw...)
	items, err := h.projectDirect(ctx, raw, peer, look)
	if err != nil {
		return nil, nil, err
	}
	for _, it := range items {
		if it.ID == id {
			return items, older, nil
		}
	}
	return nil, nil, routeErr(http.StatusNotFound, "item "+id+" is not in this conversation")
}

// ConversationRow is one row of GET /conversations.
type ConversationRow struct {
	Peer          string  `json:"peer"`
	DisplayName   string  `json:"display_name"`
	Role          string  `json:"role,omitempty"`
	Online        *bool   `json:"online,omitempty"`
	LastItemAt    *string `json:"last_item_at"`
	UnreadCount   int     `json:"unread_count"`
	OpenAsksCount int     `json:"open_asks_count"`
}

func (h *Hub) handleConversations(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	rows, err := h.conversations(r.Context())
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": rows})
}

// conversations is the picker: the Every agent totals row, then each peer
// the human has an item with (newest first), and the orchestrator always.
func (h *Hub) conversations(ctx context.Context) ([]ConversationRow, error) {
	stats, err := h.store.ConversationPeers(ctx)
	if err != nil {
		return nil, err
	}
	open, err := h.inbox.OpenAsks(ctx)
	if err != nil {
		return nil, err
	}
	openBy := map[string]int{}
	for _, it := range open {
		openBy[it.FromPeerID]++
	}
	human, _ := h.humanPeer()
	look := convLookup{h}
	all := ConversationRow{Peer: conversation.AllPeers, DisplayName: "Every agent"}
	rows := []ConversationRow{}
	seen := map[string]bool{string(human): true}
	for _, st := range stats {
		if seen[st.Peer] {
			continue
		}
		seen[st.Peer] = true
		row := h.conversationRow(st.Peer, st.Name, look)
		last := st.LastItemAt
		row.LastItemAt, row.UnreadCount, row.OpenAsksCount = &last, st.Unread, openBy[st.Peer]
		rows = append(rows, row)
		all.UnreadCount += st.Unread
		if all.LastItemAt == nil || last > *all.LastItemAt {
			all.LastItemAt = &last
		}
	}
	all.OpenAsksCount = len(open)
	// The orchestrator is the front door: always listed.
	orchestrators := []*proto.Peer{}
	for _, p := range h.ask.reg.GetAllPeers() {
		if p.Role == proto.RoleOrchestrator && !seen[string(p.PeerID)] {
			orchestrators = append(orchestrators, p)
		}
	}
	sort.Slice(orchestrators, func(a, b int) bool { return orchestrators[a].PeerID < orchestrators[b].PeerID })
	for _, p := range orchestrators {
		seen[string(p.PeerID)] = true
		rows = append(rows, h.conversationRow(string(p.PeerID), string(p.DisplayName), look))
	}
	return append([]ConversationRow{all}, rows...), nil
}

func (h *Hub) conversationRow(peer, recorded string, look convLookup) ConversationRow {
	row := ConversationRow{Peer: peer, DisplayName: recorded}
	if name, role, ok := look.Peer(peer); ok {
		row.DisplayName, row.Role = name, role
	}
	if p, ok := h.ask.reg.GetPeer(proto.PeerID(peer)); ok {
		online := p.Status == proto.StatusOnline || p.Status == proto.StatusBusy
		row.Online = &online
	}
	return row
}
