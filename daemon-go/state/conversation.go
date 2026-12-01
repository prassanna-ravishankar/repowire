package state

import (
	"context"
	"fmt"
)

// ConversationPage selects a page of the human's inbox items (both
// directions) for the conversation projection (#740): one peer's, or every
// peer's when Peer is "". Before pages older items, newest first; After
// pages newer ones, oldest first; neither is the newest page.
type ConversationPage struct {
	Peer   string
	Before *PageCursor
	After  *PageCursor
	Limit  int
}

// ConversationInbox returns the items a peer's conversation may hold: those
// sent by or to the peer, and the answers to the human's asks to the peer
// (a delegate may have sent them). Placement is the projection's call: the
// caller filters by thread root.
func (s *Store) ConversationInbox(ctx context.Context, page ConversationPage) ([]InboxItem, error) {
	limit := page.Limit
	if limit <= 0 {
		limit = 50
	}
	where, order := `1 = 1`, `created_at DESC, id DESC`
	var args []any
	if page.Peer != "" {
		where = `(from_peer_id = ? OR to_peer_id = ? OR (direction = 'in' AND kind = 'answer' AND correlation_id IN
			(SELECT correlation_id FROM inbox_items WHERE direction = 'out' AND to_peer_id = ?)))`
		args = append(args, page.Peer, page.Peer, page.Peer)
	}
	switch {
	case page.Before != nil && page.After != nil:
		return nil, fmt.Errorf("conversation inbox: before or after, not both")
	case page.Before != nil:
		where += ` AND (created_at, id) < (?, ?)`
		args = append(args, page.Before.At, page.Before.ID)
	case page.After != nil:
		where += ` AND (created_at, id) > (?, ?)`
		args = append(args, page.After.At, page.After.ID)
		order = `created_at ASC, id ASC`
	}
	return s.inboxItemsWhere(ctx, where+` ORDER BY `+order+` LIMIT ?`, append(args, limit)...)
}

// InboxOutAsks returns the human's outbound asks with these correlation ids:
// the roots an answer is placed under.
func (s *Store) InboxOutAsks(ctx context.Context, cids []string) ([]InboxItem, error) {
	if len(cids) == 0 {
		return nil, nil
	}
	args := make([]any, len(cids))
	for i, cid := range cids {
		args[i] = cid
	}
	return s.inboxItemsWhere(ctx, `direction = 'out' AND correlation_id IN (`+placeholders(len(cids))+`)`, args...)
}

// ConversationPeers is, per peer, the newest inbox item time and how many
// items to the human are unread, over both directions.
type ConversationPeerStat struct {
	Peer       string
	Name       string
	LastItemAt string
	Unread     int
}

// ConversationPeers lists every peer the human has an inbox item with,
// newest first. Unread counts items to the human from the peer that are
// unread and unresolved.
func (s *Store) ConversationPeers(ctx context.Context) ([]ConversationPeerStat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT peer, MAX(name), MAX(created_at), SUM(unread) FROM (
		SELECT from_peer_id AS peer, from_name AS name, created_at,
			CASE WHEN read_at IS NULL AND resolved_at IS NULL THEN 1 ELSE 0 END AS unread
		FROM inbox_items WHERE direction = 'in' AND from_peer_id IS NOT NULL
		UNION ALL
		SELECT to_peer_id, to_name, created_at, 0 FROM inbox_items WHERE direction = 'out' AND to_peer_id IS NOT NULL
	) GROUP BY peer ORDER BY MAX(created_at) DESC`)
	if err != nil {
		return nil, fmt.Errorf("conversation peers: %w", err)
	}
	defer rows.Close()
	var out []ConversationPeerStat
	for rows.Next() {
		var st ConversationPeerStat
		if err := rows.Scan(&st.Peer, &st.Name, &st.LastItemAt, &st.Unread); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// inboxItemsWhere selects inbox items by a where clause (with any ORDER BY
// and LIMIT appended) and attaches their push records.
func (s *Store) inboxItemsWhere(ctx context.Context, clause string, args ...any) ([]InboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+inboxColumns+` FROM inbox_items WHERE `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("inbox items: %w", err)
	}
	var items []InboxItem
	var ids []string
	for rows.Next() {
		item, err := scanInboxItem(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		items = append(items, *item)
		ids = append(ids, item.ID)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	pushes, err := s.inboxPushes(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Pushes = pushes[items[i].ID]
	}
	return items, nil
}

// ActivityTrace is a delivery-trace stage as the conversation projection
// reads it.
type ActivityTrace struct {
	ID         string
	TraceID    string
	Kind       string
	Stage      string
	Status     string
	PeerID     string
	FromPeerID string
	TS         string
}

// ActivityEvent is a journal event as the conversation projection reads it;
// Text is a chat turn's words.
type ActivityEvent struct {
	ID       string
	Type     string
	At       string
	PeerID   string
	PeerName string
	Text     string
}

func anyList(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// PeerMessagesLinked returns the peer messages whose correlation id or
// in_reply_to is one of keys (Chatter's links), oldest first.
func (s *Store) PeerMessagesLinked(ctx context.Context, keys []string) ([]PeerMessage, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	marks := placeholders(len(keys))
	args := append(anyList(keys), anyList(keys)...)
	return s.peerMessagesWhere(ctx, `correlation_id IN (`+marks+`) OR in_reply_to IN (`+marks+`) ORDER BY created_at, id`, args...)
}

// PeerMessagesAbout pages the peer messages a peer sent or received (every
// message when peer is ""), newest first.
func (s *Store) PeerMessagesAbout(ctx context.Context, peer string, before *PageCursor, limit int) ([]PeerMessage, error) {
	where, args := `1 = 1`, []any{}
	if peer != "" {
		where, args = `(peer_id = ? OR from_peer_id = ?)`, []any{peer, peer}
	}
	if before != nil {
		where += ` AND (created_at, id) < (?, ?)`
		args = append(args, before.At, before.ID)
	}
	return s.peerMessagesWhere(ctx, where+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit)...)
}

func (s *Store) peerMessagesWhere(ctx context.Context, clause string, args ...any) ([]PeerMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+peerMessageColumns+` FROM peer_messages WHERE `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("peer messages: %w", err)
	}
	defer rows.Close()
	var out []PeerMessage
	for rows.Next() {
		msg, err := scanPeerMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *msg)
	}
	return out, rows.Err()
}

// TracesOf returns the stages of the given traces, oldest first.
func (s *Store) TracesOf(ctx context.Context, traceIDs []string) ([]ActivityTrace, error) {
	if len(traceIDs) == 0 {
		return nil, nil
	}
	return s.tracesWhere(ctx, `trace_id IN (`+placeholders(len(traceIDs))+`) ORDER BY ts, id`, anyList(traceIDs)...)
}

// TracesAbout pages the stages naming a peer (every stage when peer is ""),
// newest first.
func (s *Store) TracesAbout(ctx context.Context, peer string, before *PageCursor, limit int) ([]ActivityTrace, error) {
	where, args := `1 = 1`, []any{}
	if peer != "" {
		where, args = `(peer_id = ? OR from_peer_id = ?)`, []any{peer, peer}
	}
	if before != nil {
		// Compared and ordered by the item id ("tr-" + id), so a page merged
		// with other sources by (time, id) neither repeats nor skips a row.
		where += ` AND (ts, 'tr-' || id) < (?, ?)`
		args = append(args, before.At, before.ID)
	}
	return s.tracesWhere(ctx, where+` ORDER BY ts DESC, 'tr-' || id DESC LIMIT ?`, append(args, limit)...)
}

func (s *Store) tracesWhere(ctx context.Context, clause string, args ...any) ([]ActivityTrace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, trace_id, kind, stage, status, COALESCE(peer_id, ''), COALESCE(from_peer_id, ''), ts
		FROM delivery_traces WHERE `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("traces: %w", err)
	}
	defer rows.Close()
	var out []ActivityTrace
	for rows.Next() {
		var t ActivityTrace
		if err := rows.Scan(&t.ID, &t.TraceID, &t.Kind, &t.Stage, &t.Status, &t.PeerID, &t.FromPeerID, &t.TS); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// EventsAbout pages journal events of the given types about a peer (every
// peer when peer is ""), newest first. A chat turn counts only when the
// agent wrote it; its words come back as Text.
func (s *Store) EventsAbout(ctx context.Context, peer string, types []string, before *PageCursor, limit int) ([]ActivityEvent, error) {
	if len(types) == 0 {
		return nil, nil
	}
	where := `type IN (` + placeholders(len(types)) + `) AND NOT (type = 'chat_turn' AND COALESCE(json_extract(payload_json, '$.role'), '') <> 'assistant')`
	args := anyList(types)
	if peer != "" {
		where += ` AND peer_id = ?`
		args = append(args, peer)
	}
	if before != nil {
		where += ` AND (timestamp, 'ev-' || event_id) < (?, ?)`
		args = append(args, before.At, before.ID)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT event_id, type, timestamp, COALESCE(peer_id, ''), COALESCE(peer_name, ''),
		CASE WHEN type = 'chat_turn' THEN COALESCE(json_extract(payload_json, '$.text'), '') ELSE '' END
		FROM events WHERE `+where+` ORDER BY timestamp DESC, 'ev-' || event_id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	defer rows.Close()
	var out []ActivityEvent
	for rows.Next() {
		var e ActivityEvent
		if err := rows.Scan(&e.ID, &e.Type, &e.At, &e.PeerID, &e.PeerName, &e.Text); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
