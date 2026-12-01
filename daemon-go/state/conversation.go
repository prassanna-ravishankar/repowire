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
