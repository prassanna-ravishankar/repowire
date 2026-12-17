package hub

// The human's conversations (#740, chat-activity-gateway section 2a): the
// read side over the projection in service/conversation. GET /conversation
// is one conversation (or every agent's, peer=*) at a zoom level, with the
// open asks; GET /conversations is the "Talking to" picker.
//
// Every request places all of the human's inbox items at once
// (conversation.Place over the inbox index) and pages, counts and jumps over
// that one placement: an item's home never depends on the page or the view.

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

const (
	conversationPageDefault = 50
	conversationPageMax     = 200
)

func (h *Hub) registerConversationRoutes(mux *http.ServeMux) {
	if h.sent == nil {
		h.sent = &sendOnce{keys: map[string]*sentKey{}, now: time.Now}
	}
	mux.HandleFunc("GET /conversation", h.requireAuth(h.handleConversation))
	mux.HandleFunc("POST /conversation", h.requireAuth(h.handleConversationPost))
	h.wireConversationEvents()
	mux.HandleFunc("GET /conversations", h.requireAuth(h.handleConversations))
}

// convLookup answers what only live state knows, for the projection.
type convLookup struct {
	h    *Hub
	memo *labelMemo // nil: labels are computed on each call
}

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

func (l convLookup) SendState(item *state.InboxItem) string {
	if l.h.ask == nil {
		return ""
	}
	ask, ok := l.h.ask.asks.Get(item.CorrelationID)
	switch {
	case !ok:
		return ""
	case !ask.Closed:
		return "open"
	}
	outcome, _ := service.SendOutcome(ask, ask.CloseReason)
	return outcome
}

// IsHuman: the human's id or name, a surface name, or a surface bridge's id
// (live or retired, as older rows recorded them).
func (l convLookup) IsHuman(idOrName string) bool {
	if idOrName == "" {
		return false
	}
	human, humanName := l.h.humanPeer()
	switch idOrName {
	case string(human), string(humanName), "human", "dashboard", "telegram", "slack":
		return true
	}
	if p, ok := l.h.ask.reg.GetPeer(proto.PeerID(idOrName)); ok {
		return proto.IsInboxSurface(p)
	}
	if l.h.reg != nil {
		if m, ok := l.h.reg.GetMapping(proto.PeerID(idOrName)); ok {
			return proto.IsMobileBridge(m.DisplayName, m.Path, m.Role)
		}
	}
	return false
}

// convIndex is every inbox item placed in its conversation, newest first.
type convIndex struct {
	rows  []state.InboxIndexRow
	place map[string]string
	// outByCID is the human's own ask item by its correlation id.
	outByCID map[string]string
}

func (h *Hub) convIndex(ctx context.Context) (convIndex, error) {
	rows, err := h.store.InboxIndex(ctx)
	if err != nil {
		return convIndex{}, err
	}
	out := map[string]string{}
	for _, r := range rows {
		if r.Direction == state.InboxOut && r.CorrelationID != "" {
			out[r.CorrelationID] = r.ID
		}
	}
	return convIndex{rows: rows, place: conversation.Place(rows), outByCID: out}, nil
}

// of is the rows placed in peer's conversation (all of them for "*"),
// newest first.
func (ix convIndex) of(peer string) []state.InboxIndexRow {
	if peer == conversation.AllPeers {
		return ix.rows
	}
	out := make([]state.InboxIndexRow, 0)
	for _, r := range ix.rows {
		if ix.place[r.ID] == peer {
			out = append(out, r)
		}
	}
	return out
}

// has reports whether any item is placed in peer's conversation.
func (ix convIndex) has(peer string) bool {
	for _, p := range ix.place {
		if p == peer {
			return true
		}
	}
	return false
}

// ConversationResponse is GET /conversation.
type ConversationResponse struct {
	Peer               string                 `json:"peer"`
	Zoom               string                 `json:"zoom"`
	Items              []conversation.Item    `json:"items"`
	Older              *string                `json:"older"`
	Newer              *string                `json:"newer"`
	OpenAsks           []conversation.OpenAsk `json:"open_asks"`
	attachmentEvidence *attachmentPageEvidence
}

// MarshalJSON adds remote when peer is an agent on another machine.
func (r ConversationResponse) MarshalJSON() ([]byte, error) {
	type plain ConversationResponse
	if r.attachmentEvidence != nil {
		return marshalAttachmentConversation(r)
	}
	return json.Marshal(struct {
		plain
		Remote *proto.RemoteRef `json:"remote,omitempty"`
	}{plain(r), proto.Remote(r.Peer)})
}

// conversationQuery is GET /conversation's parameters.
type conversationQuery struct {
	peer, zoom, before, after, around, types string
	limit                                    int
}

func (h *Hub) handleConversation(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	h.repairHumanRemote(r.Context())
	q := r.URL.Query()
	query := conversationQuery{peer: q.Get("peer"), zoom: q.Get("zoom"), before: q.Get("before"), after: q.Get("after"),
		around: q.Get("around"), types: q.Get("types"), limit: conversationPageDefault}
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > conversationPageMax {
			writeJSONError(w, http.StatusBadRequest, "limit is 1 to 200")
			return
		}
		query.limit = n
	}
	result, err := h.conversation(r.Context(), query)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// conversationPeer resolves the peer parameter: "*" for every agent, a peer
// the daemon knows, or one the human has items with (a retired peer still
// has its conversation).
func (h *Hub) conversationPeer(raw string, ix convIndex) (string, error) {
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
	if ix.has(raw) {
		return raw, nil
	}
	return "", routeErr(http.StatusNotFound, "no peer "+raw)
}

func (h *Hub) conversation(ctx context.Context, q conversationQuery) (ConversationResponse, error) {
	if q.zoom == "" {
		q.zoom = conversation.ZoomDirect
	}
	switch q.zoom {
	case conversation.ZoomDirect, conversation.ZoomChatter, conversation.ZoomAll:
	default:
		return ConversationResponse{}, routeErr(http.StatusBadRequest, "zoom is direct, chatter or all")
	}
	set := 0
	for _, v := range []string{q.before, q.after, q.around} {
		if v != "" {
			set++
		}
	}
	if set > 1 {
		return ConversationResponse{}, routeErr(http.StatusBadRequest, "one of before, after or around")
	}
	if q.after != "" && q.zoom == conversation.ZoomAll {
		return ConversationResponse{}, routeErr(http.StatusBadRequest, "the all zoom pages older only (before)")
	}
	typeSet, err := conversationTypes(q.types, q.zoom)
	if err != nil {
		return ConversationResponse{}, err
	}
	ix, err := h.convIndex(ctx)
	if err != nil {
		return ConversationResponse{}, err
	}
	peer, err := h.conversationPeer(q.peer, ix)
	if err != nil {
		return ConversationResponse{}, err
	}
	var before, after *state.PageCursor
	if q.before != "" {
		c, err := decodeCursor(q.before)
		if err != nil {
			return ConversationResponse{}, err
		}
		before = &c
	}
	if q.after != "" {
		c, err := decodeCursor(q.after)
		if err != nil {
			return ConversationResponse{}, err
		}
		after = &c
	}
	look := h.lookup()

	resp := ConversationResponse{Peer: peer, Zoom: q.zoom}
	if q.zoom == conversation.ZoomAll {
		resp.Items, resp.Older, err = h.allPage(ctx, ix, peer, before, q.around, q.limit, typeSet, look)
	} else {
		var page directPage
		page, err = h.directPage(ctx, ix, peer, before, after, q.around, q.limit, look)
		resp.Items, resp.Older, resp.Newer = page.items, page.older, page.newer
		if err == nil && q.zoom == conversation.ZoomDirect {
			h.withTurns(ctx, peer, resp.Items)
			resp.attachmentEvidence = projectAttachmentEvidence(page.items, page.sources, h.localAttachmentStoreID())
		}
		if err == nil && q.zoom == conversation.ZoomChatter {
			resp.Items, err = h.chatter(ctx, page, look)
		}
	}
	if err != nil {
		return ConversationResponse{}, err
	}
	open, err := h.inbox.OpenAsks(ctx)
	if err != nil {
		return ConversationResponse{}, err
	}
	if resp.Items == nil {
		resp.Items = []conversation.Item{}
	}
	resp.OpenAsks = conversation.OpenAsks(open, ix.place, look)
	return resp, nil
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

// directPage is a Direct page and where it sits: the times just past its
// ends, which bound the Chatter linked to it.
type directPage struct {
	items        []conversation.Item
	sources      map[string]state.InboxItem
	older, newer *string
	lowerAt      string // the page's oldest item, when an older page exists
	upperAt      string // the next newer item's time, when a newer page exists
}

func cursorOf(r state.InboxIndexRow) *string {
	c := encodeCursor(state.PageCursor{At: r.CreatedAt, ID: r.ID})
	return &c
}

func rowBefore(r state.InboxIndexRow, c *state.PageCursor) bool {
	return r.CreatedAt < c.At || (r.CreatedAt == c.At && r.ID < c.ID)
}

func rowAfter(r state.InboxIndexRow, c *state.PageCursor) bool {
	return r.CreatedAt > c.At || (r.CreatedAt == c.At && r.ID > c.ID)
}

// directPage selects a Direct page from the placed rows (newest first): the
// newest, the one before or after a cursor, or the one centred on an item.
func (h *Hub) directPage(ctx context.Context, ix convIndex, peer string, before, after *state.PageCursor, around string, limit int, look conversation.Lookup) (directPage, error) {
	rows := ix.of(peer)
	start, end := 0, min(len(rows), limit)
	switch {
	case around != "":
		k := -1
		for i, r := range rows {
			if r.ID == around {
				k = i
				break
			}
		}
		if k < 0 {
			return directPage{}, routeErrCode(http.StatusNotFound, "not_in_zoom", "item "+around+" is not in this conversation at this zoom")
		}
		newerSide := (limit - 1) - (limit-1)/2
		start = max(0, k-newerSide)
		end = min(len(rows), start+limit)
	case before != nil:
		start = sort.Search(len(rows), func(i int) bool { return rowBefore(rows[i], before) })
		end = min(len(rows), start+limit)
	case after != nil:
		// The rows newer than the cursor sit before its position: the page
		// is the limit of them nearest to it.
		end = sort.Search(len(rows), func(i int) bool { return !rowAfter(rows[i], after) })
		start = max(0, end-limit)
	}
	pageRows := rows[start:end]
	page := directPage{}
	if end < len(rows) && len(pageRows) > 0 {
		page.older = cursorOf(pageRows[len(pageRows)-1])
		page.lowerAt = pageRows[len(pageRows)-1].CreatedAt
	}
	if start > 0 && len(pageRows) > 0 {
		page.newer = cursorOf(pageRows[0])
		page.upperAt = rows[start-1].CreatedAt
	}
	items, sources, err := h.loadDirect(ctx, pageRows, ix, look)
	page.items, page.sources = items, sources
	return page, err
}

// loadDirect loads and projects rows (newest first) as Direct items, oldest
// first.
func (h *Hub) loadDirect(ctx context.Context, rows []state.InboxIndexRow, ix convIndex, look conversation.Lookup) ([]conversation.Item, map[string]state.InboxItem, error) {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	loaded, err := h.store.InboxItemsByID(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]state.InboxItem, len(loaded))
	for _, it := range loaded {
		byID[it.ID] = it
	}
	ordered := make([]state.InboxItem, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		if it, ok := byID[rows[i].ID]; ok {
			ordered = append(ordered, it)
		}
	}
	items := conversation.Direct(ordered, ix.place, look)
	if err := h.attachSentMessageIDs(ctx, items, byID); err != nil {
		return nil, nil, err
	}
	// An answer to the human's ask replies to the human's item, so a client
	// draws the reply link without matching correlation ids. Only an answer:
	// an agent's progress note on that ask carries its correlation id too,
	// and is not a reply to it (#745).
	for i := range items {
		if it := &items[i]; it.InReplyTo == "" && it.From.Role != "human" && it.Kind == "message" && it.CorrelationID != "" && byID[it.ID].Kind == "answer" {
			if parent := ix.outByCID[it.CorrelationID]; parent != "" && parent != it.ID {
				it.InReplyTo = parent
			}
		}
	}
	return items, byID, nil
}

// attachSentMessageIDs gives each send of the human's the msg- id it became,
// so a client ties it to the agent's transcript turn exactly rather than by
// text (#876). An ask is matched on correlation id, sender and recipient as
// the inbox item records them, omitted unless exactly one message matches;
// mail on its delivery (trace) id, with the same sender and recipient.
func (h *Hub) attachSentMessageIDs(ctx context.Context, items []conversation.Item, byID map[string]state.InboxItem) error {
	keys := map[int]state.SendKey{}
	var sends []state.SendKey
	mail := map[int]state.InboxItem{}
	var traces []string
	for i := range items {
		it := &items[i]
		rec, ok := byID[it.ID]
		if !ok || it.From.Role != "human" || rec.FromPeerID == "" || rec.ToPeerID == "" {
			continue
		}
		if rec.CorrelationID == "" || rec.Kind != "ask" {
			if rec.TraceID != "" && rec.TraceKind == "notify" {
				mail[i] = rec
				traces = append(traces, rec.TraceID)
			}
			continue
		}
		k := state.SendKey{CorrelationID: rec.CorrelationID, From: rec.FromPeerID, To: rec.ToPeerID}
		keys[i] = k
		sends = append(sends, k)
	}
	if len(traces) > 0 {
		msgs, err := h.store.PeerMessagesByTrace(ctx, traces)
		if err != nil {
			return err
		}
		for i, rec := range mail {
			for _, m := range msgs {
				if m.TraceID == rec.TraceID && m.FromPeerID == rec.FromPeerID && m.PeerID == rec.ToPeerID {
					items[i].MessageID = m.ID
					break
				}
			}
		}
	}
	if len(sends) == 0 {
		return nil
	}
	ids, err := h.store.SentMessageIDs(ctx, sends)
	if err != nil {
		return err
	}
	for i, k := range keys {
		items[i].MessageID = ids[k]
	}
	return nil
}

// chatter adds to a Direct page what its items set off: linked peer messages
// (up to three hops) and ask stages. Linked items outside the page's window
// (before its oldest item when an older page exists, or from the next newer
// item on) are left to the page they fall in.
func (h *Hub) chatter(ctx context.Context, page directPage, look conversation.Lookup) ([]conversation.Item, error) {
	direct := page.items
	if len(direct) == 0 {
		return direct, nil
	}
	l := conversation.LinkSeed(direct)
	copies, err := h.store.PeerMessagesByTrace(ctx, conversation.Deliveries(direct))
	if err != nil {
		return nil, err
	}
	l.Copies(direct, copies)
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
	merged := conversation.Chatter(direct, l, msgs, traces, look)
	out := merged[:0]
	for _, it := range merged {
		if it.Source != "inbox" && ((page.lowerAt != "" && it.CreatedAt < page.lowerAt) || (page.upperAt != "" && it.CreatedAt >= page.upperAt)) {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

// allPage is everything about the peer, merged by time: the human's items,
// peer messages, trace stages and journal events, newest page first (or the
// page before cursor, or the page ending at item around).
func (h *Hub) allPage(ctx context.Context, ix convIndex, peer string, cursor *state.PageCursor, around string, limit int, types map[string]bool, look conversation.Lookup) ([]conversation.Item, *string, error) {
	if around != "" {
		at, err := h.itemTime(ctx, around)
		if err != nil {
			return nil, nil, err
		}
		// The page ending at the item: it and what came before.
		cursor = &state.PageCursor{At: at, ID: around + "￿"}
	}
	filter := peer
	if peer == conversation.AllPeers {
		filter = ""
	}
	// No filter is the default view: the conversation and what needs
	// attention, not peer and system events (conversation.DefaultTypes).
	if len(types) == 0 {
		types = conversation.DefaultTypes
	}
	want := func(t string) bool { return types[t] }
	n := limit + 1
	var all []conversation.Item
	var pageMsgs []state.PeerMessage
	// frontier is how far down every source has been read: a source that
	// drops rows after reading a full batch (human copies, hidden events) or
	// a trace scan cut by its budget may hold unread items just below its
	// oldest row, some of them shown. The page ends at the newest such row,
	// and the next page resumes there, so paging skips nothing (#1443).
	// Direct rows are never dropped, so a full batch of them fills the page.
	var frontier *state.PageCursor
	readTo := func(at, id string) {
		if c := (state.PageCursor{At: at, ID: id}); frontier == nil || c.At > frontier.At || c.At == frontier.At && c.ID > frontier.ID {
			frontier = &c
		}
	}
	if want("message") {
		var rows []state.InboxIndexRow
		for _, r := range ix.of(peer) {
			if cursor == nil || rowBefore(r, cursor) {
				rows = append(rows, r)
				if len(rows) == n {
					break
				}
			}
		}
		direct, _, err := h.loadDirect(ctx, rows, ix, look)
		if err != nil {
			return nil, nil, err
		}
		all = append(all, direct...)
		msgs, err := h.store.PeerMessagesAbout(ctx, filter, cursor, n)
		if err != nil {
			return nil, nil, err
		}
		if len(msgs) == n {
			readTo(msgs[n-1].CreatedAt, msgs[n-1].ID)
		}
		for i := range msgs {
			if conversation.HumanCopy(&msgs[i], look) {
				continue
			}
			pageMsgs = append(pageMsgs, msgs[i])
			all = append(all, conversation.MessageItem(&msgs[i], look))
		}
	}
	if want("ask_flow") || want("delivery") {
		items, cut, err := h.tracePage(ctx, filter, cursor, n, want, look)
		if err != nil {
			return nil, nil, err
		}
		all = append(all, items...)
		if cut != nil {
			readTo(cut.At, cut.ID)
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
	if len(events) == n {
		readTo(events[n-1].At, "ev-"+events[n-1].ID)
	}
	for _, e := range events {
		if it, ok := conversation.EventItem(e, look); ok {
			all = append(all, it)
		}
	}
	all = conversation.FilterTypes(all, types)
	var deferred []conversation.Item // older than the frontier: anchors only
	if frontier != nil {
		// What is older than the frontier is left to the next page.
		var kept []conversation.Item
		for _, it := range all {
			if it.CreatedAt < frontier.At || it.CreatedAt == frontier.At && it.ID < frontier.ID {
				deferred = append(deferred, it)
			} else {
				kept = append(kept, it)
			}
		}
		all = kept
		conversation.SortOldestFirst(deferred)
	}
	conversation.SortOldestFirst(all)
	var older *string
	if len(all) > limit {
		all = all[len(all)-limit:]
		c := encodeCursor(state.PageCursor{At: all[0].CreatedAt, ID: all[0].ID})
		older = &c
	} else if frontier != nil {
		c := encodeCursor(*frontier)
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
	// Items left to the next page still anchor this one's activity: an
	// activity row's Direct item may be older than the frontier.
	anchored := append(deferred, all...)
	var direct []conversation.Item
	for _, it := range anchored {
		if it.Source == "inbox" {
			direct = append(direct, it)
		}
	}
	copies, err := h.store.PeerMessagesByTrace(ctx, conversation.Deliveries(direct))
	if err != nil {
		return nil, nil, err
	}
	conversation.AnchorAll(anchored, pageMsgs, copies)
	all = anchored[len(deferred):]
	if around != "" && (len(all) == 0 || all[len(all)-1].ID != around) {
		return nil, nil, routeErrCode(http.StatusNotFound, "not_in_zoom", "item "+around+" is not in this conversation at all")
	}
	return all, older, nil
}

// traceScanRows and traceScanBatches bound the trace rows one All page
// examines: at most traceScanBatches batches of traceScanRows rows, newest
// first, each its own short query on the time index, so the store's one
// connection is held about a millisecond at a time (#1443).
var traceScanRows, traceScanBatches = 256, 8

// tracePage reads trace stages newest first, before cursor, in batches,
// until n of them about peer ("" for every peer) show as a type the page
// wants, the history ends, or the scan budget is spent. Most stages are
// hidden, so a page that took only the first n rows could come back empty
// with no cursor (#1443). A batch reads every peer's rows and keeps peer's
// here, so it examines exactly the rows it reads, however sparse peer is.
// When the budget is spent, cut is where the scan stopped: the page ends
// there and the next resumes from it.
func (h *Hub) tracePage(ctx context.Context, peer string, cursor *state.PageCursor, n int, want func(string) bool, look conversation.Lookup) (items []conversation.Item, cut *state.PageCursor, err error) {
	for batch := 0; ; batch++ {
		rows, err := h.store.TracesAbout(ctx, "", cursor, traceScanRows)
		if err != nil {
			return nil, nil, err
		}
		var traces []state.ActivityTrace
		for _, t := range rows {
			if peer == "" || t.PeerID == peer || t.FromPeerID == peer {
				traces = append(traces, t)
			}
		}
		// A queued row shows only while the delivery still waits.
		var queued []string
		for _, t := range traces {
			if conversation.Queued(t.Stage) {
				queued = append(queued, t.TraceID)
			}
		}
		settled, err := h.store.SettledTraces(ctx, queued)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range traces {
			if conversation.Queued(t.Stage) && settled[t.TraceID] {
				continue
			}
			if it, shown := conversation.TraceItem(t, look); shown && want(it.Type) {
				items = append(items, it)
			}
		}
		if len(rows) < traceScanRows || len(items) >= n {
			return items, nil, nil
		}
		last := rows[len(rows)-1]
		cursor = &state.PageCursor{At: last.TS, ID: "tr-" + last.ID}
		if batch+1 >= traceScanBatches {
			return items, cursor, nil
		}
	}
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

// ConversationRow is one row of GET /conversations.
type ConversationRow struct {
	Peer          string  `json:"peer"`
	DisplayName   string  `json:"display_name"`
	Label         string  `json:"label,omitempty"`
	Role          string  `json:"role,omitempty"`
	Online        *bool   `json:"online,omitempty"`
	LastItemAt    *string `json:"last_item_at"`
	UnreadCount   int     `json:"unread_count"`
	OpenAsksCount int     `json:"open_asks_count"`
}

// MarshalJSON adds remote when the row's peer is an agent on another
// machine, so a client turns the row back into its agent without parsing.
func (r ConversationRow) MarshalJSON() ([]byte, error) {
	type plain ConversationRow
	return json.Marshal(struct {
		plain
		Remote *proto.RemoteRef `json:"remote,omitempty"`
	}{plain(r), proto.Remote(r.Peer)})
}

// conversationCapabilities tells clients what this daemon's conversation API
// can do. Clients reach it through the relay, which answers GET /health
// itself, so this list is where they learn it. A key appears once supported.
//   - forward: POST /conversation takes forward (#753).
//   - outbound_state: the human's own sends carry state (#762 item 5).
//   - mail: the human's sends are mail: they open nothing, and read sent,
//     then read (state, read_at). Needs-you is the agents' questions only.
var conversationCapabilities = map[string]bool{"forward": true, "outbound_state": true, "mail": true}

func (h *Hub) handleConversations(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	rows, err := h.conversations(r.Context())
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": rows, "capabilities": conversationCapabilities})
}

// conversations is the picker: the Every agent totals row, then each
// conversation with items (newest first), and the orchestrator always. Its
// counts come from the same placement GET /conversation pages over.
func (h *Hub) conversations(ctx context.Context) ([]ConversationRow, error) {
	ix, err := h.convIndex(ctx)
	if err != nil {
		return nil, err
	}
	open, err := h.inbox.OpenAsks(ctx)
	if err != nil {
		return nil, err
	}
	openBy := map[string]int{}
	for _, it := range open {
		openBy[ix.place[it.ID]]++
	}
	human, _ := h.humanPeer()
	look := h.lookup()
	all := ConversationRow{Peer: conversation.AllPeers, DisplayName: "Every agent", OpenAsksCount: len(open)}
	byPeer := map[string]*ConversationRow{}
	var order []string
	// The name each peer was recorded under in any item, for a row whose
	// newest item does not name it (a reply placed by its thread).
	named := map[string]string{}
	for _, r := range ix.rows {
		for id, name := range map[string]string{r.FromPeerID: r.FromName, r.ToPeerID: r.ToName} {
			if id != "" && name != "" && name != id && named[id] == "" {
				named[id] = name
			}
		}
	}
	for _, r := range ix.rows { // newest first
		peer := ix.place[r.ID]
		if peer == "" || peer == string(human) {
			continue
		}
		row := byPeer[peer]
		if row == nil {
			recorded := named[peer]
			built := h.conversationRow(peer, recorded, look)
			last := r.CreatedAt
			built.LastItemAt = &last
			built.OpenAsksCount = openBy[peer]
			row = &built
			byPeer[peer] = row
			order = append(order, peer)
			if all.LastItemAt == nil {
				all.LastItemAt = &last
			}
		}
		if r.Direction == state.InboxIn && !r.Read && !r.Resolved {
			row.UnreadCount++
			all.UnreadCount++
		}
	}
	rows := make([]ConversationRow, 0, len(order)+1)
	for _, p := range order {
		rows = append(rows, *byPeer[p])
	}
	// The orchestrator is the front door: always listed.
	var orchestrators []*proto.Peer
	for _, p := range h.ask.reg.GetAllPeers() {
		if p.Role == proto.RoleOrchestrator && byPeer[string(p.PeerID)] == nil {
			orchestrators = append(orchestrators, p)
		}
	}
	sort.Slice(orchestrators, func(a, b int) bool { return orchestrators[a].PeerID < orchestrators[b].PeerID })
	for _, p := range orchestrators {
		rows = append(rows, h.conversationRow(string(p.PeerID), string(p.DisplayName), look))
	}
	return append([]ConversationRow{all}, rows...), nil
}

func (h *Hub) conversationRow(peer, recorded string, look convLookup) ConversationRow {
	row := ConversationRow{Peer: peer, DisplayName: recorded}
	if name, role, ok := look.Peer(peer); ok {
		row.DisplayName, row.Role = name, role
	}
	// An agent is shown by its name, never by an id: one on another machine
	// as name@machine. With no name recorded (a peer no longer registered)
	// the daemon leaves display_name empty, and surfaces say "an agent", or
	// "an agent on <remote.machine>".
	if proto.Remote(row.DisplayName) != nil {
		row.DisplayName = ""
	}
	if p, ok := h.ask.reg.GetPeer(proto.PeerID(peer)); ok {
		online := p.Status == proto.StatusOnline || p.Status == proto.StatusBusy
		row.Online = &online
	}
	row.Label = look.Label(peer)
	return row
}
