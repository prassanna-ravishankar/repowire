package state

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// inboxItemsWhere selects inbox items by a where clause (with any ORDER BY
// and LIMIT appended) and attaches their push records.
func (s *Store) inboxItemsWhere(ctx context.Context, clause string, args ...any) ([]InboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+inboxSelect+` FROM inbox_items WHERE `+clause, args...)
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
	Reason     string // detail.reason: why a queued copy was dropped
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

// PeerMessagesByTrace returns the peer messages recorded for deliveries
// (trace ids): a human item's message copy shares its delivery id.
func (s *Store) PeerMessagesByTrace(ctx context.Context, traceIDs []string) ([]PeerMessage, error) {
	if len(traceIDs) == 0 {
		return nil, nil
	}
	return s.peerMessagesWhere(ctx, `trace_id IN (`+placeholders(len(traceIDs))+`)`, anyList(traceIDs)...)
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

// TraceStages narrows TracesAbout to the stages a reader shows: Shown
// always, OnFail only when recorded failed. The zero value is every stage.
type TraceStages struct{ Shown, OnFail []string }

// TracesAbout pages the stages naming a peer (every stage when peer is ""),
// of the given stages, newest first. The stages are chosen before the limit,
// so a stage the reader hides never takes a row's place on a page (#1443).
func (s *Store) TracesAbout(ctx context.Context, peer string, stages TraceStages, before *PageCursor, limit int) ([]ActivityTrace, error) {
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
	const newest = ` ORDER BY ts DESC, 'tr-' || id DESC LIMIT ?`
	if len(stages.Shown)+len(stages.OnFail) == 0 {
		return s.traces(ctx, `SELECT `+traceColumns+` FROM delivery_traces WHERE `+where+newest, append(args, limit)...)
	}
	// One newest-first part per stage, each on the (stage, ts) index and
	// stopping at the limit, merged: a page costs about the same however
	// dense or sparse its stages are in the history.
	var parts []string
	var all []any
	part := func(stage, also string) {
		parts = append(parts, `SELECT * FROM (SELECT `+traceColumns+` FROM delivery_traces WHERE `+where+` AND stage = ?`+also+newest+`)`)
		all = append(append(all, args...), stage, limit)
	}
	for _, stage := range stages.Shown {
		part(stage, "")
	}
	for _, stage := range stages.OnFail {
		part(stage, ` AND status = 'fail'`)
	}
	return s.traces(ctx, `SELECT * FROM (`+strings.Join(parts, ` UNION ALL `)+`)`+newest, append(all, limit)...)
}

// traceColumns are an ActivityTrace's columns, in traces' scan order.
const traceColumns = `id, trace_id, kind, stage, status, COALESCE(peer_id, '') AS peer, COALESCE(from_peer_id, '') AS from_peer, ts,
	CASE WHEN json_valid(detail_json) THEN COALESCE(json_extract(detail_json, '$.reason'), '') ELSE '' END AS reason`

func (s *Store) tracesWhere(ctx context.Context, clause string, args ...any) ([]ActivityTrace, error) {
	return s.traces(ctx, `SELECT `+traceColumns+` FROM delivery_traces WHERE `+clause, args...)
}

func (s *Store) traces(ctx context.Context, query string, args ...any) ([]ActivityTrace, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("traces: %w", err)
	}
	defer rows.Close()
	var out []ActivityTrace
	for rows.Next() {
		var t ActivityTrace
		if err := rows.Scan(&t.ID, &t.TraceID, &t.Kind, &t.Stage, &t.Status, &t.PeerID, &t.FromPeerID, &t.TS, &t.Reason); err != nil {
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

// InboxIndexRow is an inbox item without its body: enough to place it in a
// conversation, order it and count it.
type InboxIndexRow struct {
	ID            string
	Direction     string
	Kind          string
	FromPeerID    string
	FromName      string
	ToPeerID      string
	ToName        string
	CorrelationID string
	InReplyTo     string
	TraceID       string
	CreatedAt     string
	Read          bool
	Resolved      bool
}

// InboxIndex returns every inbox item's index row, newest first. The
// conversation projection places all of them at once, so an item's home never
// depends on which page was loaded.
func (s *Store) InboxIndex(ctx context.Context) ([]InboxIndexRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, direction, kind, COALESCE(from_peer_id, ''), from_name,
		COALESCE(to_peer_id, ''), to_name, COALESCE(correlation_id, ''), COALESCE(in_reply_to, ''), COALESCE(trace_id, ''), created_at,
		read_at IS NOT NULL, resolved_at IS NOT NULL
		FROM inbox_items ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("inbox index: %w", err)
	}
	defer rows.Close()
	var out []InboxIndexRow
	for rows.Next() {
		var r InboxIndexRow
		if err := rows.Scan(&r.ID, &r.Direction, &r.Kind, &r.FromPeerID, &r.FromName, &r.ToPeerID, &r.ToName,
			&r.CorrelationID, &r.InReplyTo, &r.TraceID, &r.CreatedAt, &r.Read, &r.Resolved); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// InboxItemsByID loads full items (with pushes) for ids, in no set order.
func (s *Store) InboxItemsByID(ctx context.Context, ids []string) ([]InboxItem, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return s.inboxItemsWhere(ctx, `id IN (`+placeholders(len(ids))+`)`, anyList(ids)...)
}

// traceSettledStages are the stages after which a queued delivery is no
// longer waiting: drained from the queue, removed from it undelivered,
// delivered, or closed.
var traceSettledStages = []string{"dequeued", "expired", "dropped", "lost", "thread_input_accepted", "websocket_sent", "hook_received", "pane_injected", "delivered", "closed", "acked", "dropped_not_addressable", "send_failed", "not_delivered"}

// SettledTraces reports which of the trace ids have a stage after which a
// queued delivery is no longer waiting (traceSettledStages), so a "queued"
// row shows only while something is still waiting.
func (s *Store) SettledTraces(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids)+len(traceSettledStages))
	for _, id := range ids {
		args = append(args, id)
	}
	for _, st := range traceSettledStages {
		args = append(args, st)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT trace_id FROM delivery_traces WHERE trace_id IN (`+placeholders(len(ids))+`) AND stage IN (`+placeholders(len(traceSettledStages))+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("settled traces: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SendKey names a send the human made: its correlation id, sender and
// recipient, as its inbox item records them.
type SendKey struct{ CorrelationID, From, To string }

// SentMessageIDs maps each send to the msg- id it became: the peer message
// with the same correlation id from that sender to that recipient. A send
// with no such message, or more than one, is left out, so a caller never
// ties a send to the wrong message (#876).
func (s *Store) SentMessageIDs(ctx context.Context, sends []SendKey) (map[SendKey]string, error) {
	out := map[SendKey]string{}
	if len(sends) == 0 {
		return out, nil
	}
	cids := make([]string, 0, len(sends))
	for _, k := range sends {
		cids = append(cids, k.CorrelationID)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, correlation_id, from_peer_id, peer_id FROM peer_messages WHERE correlation_id IN (`+placeholders(len(cids))+`)`, anyList(cids)...)
	if err != nil {
		return nil, fmt.Errorf("sent message ids: %w", err)
	}
	defer rows.Close()
	found := map[SendKey][]string{}
	for rows.Next() {
		var id, cid, from, to sql.NullString
		if err := rows.Scan(&id, &cid, &from, &to); err != nil {
			return nil, err
		}
		k := SendKey{cid.String, from.String, to.String}
		found[k] = append(found[k], id.String)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, k := range sends {
		if ids := found[k]; len(ids) == 1 {
			out[k] = ids[0]
		}
	}
	return out, nil
}
