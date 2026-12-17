package state

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Inbox directions: "in" items were addressed to the human; "out" items record
// what the human sent from a surface, so replies can thread against them.
const (
	InboxIn  = "in"
	InboxOut = "out"
)

// Inbox push statuses, one per (item, surface).
const (
	PushPushed = "pushed"
	PushFailed = "failed"
	// PushHeld: the surface is in quiet hours and the item waits for the
	// window to end (#476). PushReleasing: a release claimed it and is
	// pushing it now; a daemon that stops mid-release returns it to held.
	// PushSkipped: released after the human had already handled it, so it
	// was never pushed. None of the three is a delivery.
	PushHeld      = "held"
	PushReleasing = "releasing"
	PushSkipped   = "skipped"
)

// InboxItem is one message in the human inbox. Text lives here and only here:
// trace rows that mention the item carry its id, never its body.
type InboxItem struct {
	ID            string
	Direction     string
	Kind          string // notify | ask | answer | broadcast
	TraceID       string // delivery_traces trace this item's stages join
	TraceKind     string // delivery_traces kind for those stages
	FromPeerID    string
	FromName      string
	ToPeerID      string
	ToName        string
	CorrelationID string
	Priority      int
	Text          string
	Attachments   []map[string]any
	Question      map[string]any
	CreatedAt     string
	ReadAt        string
	ReadSurface   string
	RepliedAt     string
	ReplySurface  string
	// ReplyText is what the human answered an ask with: their words, or the
	// chosen option's title. ReplyOptionID is that option's id. Both are
	// empty for a reply that carried no text (a bare acknowledgement).
	ReplyText     string
	ReplyOptionID string
	// InReplyTo is what the sender replied to (see PeerMessage.InReplyTo).
	InReplyTo string
	// Resolution is set when something other than the human closed the item
	// (#732): "withdrawn" (an ask cancelled by its sender, the operator or an
	// orchestrator) or "resolved" (a notice its sender closed). ResolvedBy is
	// who did it (a peer id, or "operator"); ResolutionReason is optional.
	Resolution       string
	ResolvedAt       string
	ResolvedBy       string
	ResolutionReason string
	Pushes           []InboxPush
	// Delivery is "" or DeliveryUncertain, read from the item's delivery
	// trace (StageDeliveryUncertain); DeliveryWarning is that stage's text.
	Delivery        string
	DeliveryWarning string
}

// DeliveryUncertain is InboxItem.Delivery for a send that may have landed
// unconfirmed: it is not sent again (#1435).
const DeliveryUncertain = "uncertain"

// InboxPush is the outcome of pushing one item to one surface. SurfaceRef is
// the first message the surface rendered (the thread anchor); Refs is every
// message it rendered, so a reply to any of them finds the item.
type InboxPush struct {
	Surface    string
	Status     string
	ErrorClass string
	SurfaceRef string
	Refs       []string
	TS         string
}

// InboxFilter narrows ListInbox. Limit <= 0 means 50.
type InboxFilter struct {
	UnreadOnly bool
	Limit      int
	// Before keeps only items older than this position in the list's own
	// order (created_at, id). It pages the plain list only: with Surface,
	// ThroughRef or MissedBy the order is a different one, so it is refused.
	Before *PageCursor
	// Surface keeps only items successfully pushed to that surface, newest
	// rendered first: by the surface's numeric ref (Telegram message ids),
	// which is its delivery order. Pushes run concurrently, so an item
	// created later can be rendered earlier.
	Surface string
	// ThroughRef, with Surface, keeps only items whose first message on the
	// surface has a numeric ref at or below it. Telegram message ids grow
	// with every message in a chat, so a message from the human bounds what
	// they can have seen.
	ThroughRef int64
	// MissedBy keeps only items that surface has no push record for, stored
	// after the newest item it has a record for written before LiveSince:
	// what it missed while it was offline, newest stored first. A push
	// recorded after the surface went live again never moves that boundary.
	MissedBy  string
	LiveSince time.Time
	// MaxSeq, with MissedBy, keeps only items stored up to that sequence (see
	// InboxSeq). ExcludeIDs drops the listed items. Both apply before Limit.
	MaxSeq     int64
	ExcludeIDs []string
	// ExcludeKind drops items of that kind (broadcasts a surface did not opt
	// into), before the limit applies.
	ExcludeKind string
}

const inboxColumns = `id, direction, kind, trace_id, trace_kind, from_peer_id, from_name,
	to_peer_id, to_name, correlation_id, priority, text, attachments_json, question_json,
	created_at, read_at, read_surface, replied_at, reply_surface, reply_text, reply_option_id, in_reply_to,
	resolved_at, resolution, resolved_by, resolution_reason`

// StageDeliveryUncertain is the delivery-trace stage that says an item's
// send may have landed, unconfirmed, and is not sent again (#1435). Its
// detail's "warning" is the text a surface shows beside the item.
const StageDeliveryUncertain = "delivery_uncertain"

// StageDeliverySettled ends an item's delivery_uncertain: the hop it
// doubted was settled another way (pulled back from the other machine).
const StageDeliverySettled = "delivery_settled"

// SettleUncertain records delivery_settled for each item on traceID whose
// delivery is doubted, so it no longer carries the caveat (#1435 review). It
// returns those items.
func (s *Store) SettleUncertain(ctx context.Context, traceID, kind string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT json_extract(detail_json, '$.item_id') FROM delivery_traces
		WHERE trace_id = ? AND stage = ? AND json_valid(detail_json)`, traceID, StageDeliveryUncertain)
	if err != nil {
		return nil, err
	}
	var items []string
	for rows.Next() {
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if id.Valid {
			items = append(items, id.String)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, id := range items {
		if err := s.RecordTrace(ctx, traceID, kind, StageDeliverySettled, "ok", traceID, "", "", map[string]any{"item_id": id}); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// inboxSelect is inboxColumns plus what an item's delivery trace says of
// it: its own latest delivery_uncertain warning, unless a later
// delivery_settled settled it, read in the same query (one indexed lookup
// per row, no query per item). A trace pruned or never written, or a stage
// with an unreadable detail, reads as NULL: no caveat.
const inboxSelect = inboxColumns + `,
	(SELECT CASE WHEN t.stage = '` + StageDeliveryUncertain + `' THEN json_extract(t.detail_json, '$.warning') END
		FROM delivery_traces t
		WHERE t.trace_id = inbox_items.trace_id
		  AND t.stage IN ('` + StageDeliveryUncertain + `', '` + StageDeliverySettled + `')
		  AND CASE WHEN json_valid(t.detail_json) THEN json_extract(t.detail_json, '$.item_id') END = inbox_items.id
		ORDER BY t.seq DESC LIMIT 1)`

// NewInboxItemID mints an inbox item id ("inb-" + 8 hex).
func NewInboxItemID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "inb-" + hex.EncodeToString(b[:])
}

// InsertInboxItem stores item, minting its id and created_at when empty.
func (s *Store) InsertInboxItem(ctx context.Context, item *InboxItem) error {
	if item.ID == "" {
		item.ID = NewInboxItemID()
	}
	if item.CreatedAt == "" {
		item.CreatedAt = s.inboxClock.next(ctx, s.db, "inbox_items", time.Now())
	}
	if item.Direction == "" {
		item.Direction = InboxIn
	}
	attachments := item.Attachments
	if attachments == nil {
		attachments = []map[string]any{}
	}
	attachmentsJSON, err := json.Marshal(attachments)
	if err != nil {
		return fmt.Errorf("marshal inbox attachments: %w", err)
	}
	var questionJSON any
	if item.Question != nil {
		b, err := json.Marshal(item.Question)
		if err != nil {
			return fmt.Errorf("marshal inbox question: %w", err)
		}
		questionJSON = string(b)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO inbox_items(`+inboxColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, NULL, NULL, NULL, ?, NULL, NULL, NULL, NULL)`,
		item.ID, item.Direction, item.Kind, item.TraceID, item.TraceKind,
		nullString(item.FromPeerID), item.FromName, nullString(item.ToPeerID), item.ToName,
		nullString(item.CorrelationID), item.Priority, item.Text, string(attachmentsJSON), questionJSON,
		item.CreatedAt, nullString(item.InReplyTo))
	if err != nil {
		return fmt.Errorf("insert inbox item: %w", err)
	}
	return nil
}

// PushedTo reports whether item has a push record for surface, whatever its
// outcome, except a hold: a held or releasing item has not been pushed yet.
func (item *InboxItem) PushedTo(surface string) bool {
	for _, p := range item.Pushes {
		if p.Surface == surface && p.Status != PushHeld && p.Status != PushReleasing {
			return true
		}
	}
	return false
}

// InboxSeq is the insertion sequence of the newest item (0 when empty); an
// item stored later has a higher one.
func (s *Store) InboxSeq(ctx context.Context) (int64, error) {
	var seq int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(rowid), 0) FROM inbox_items`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("inbox seq: %w", err)
	}
	return seq, nil
}

// InboxItem loads one item with its push records; (nil, nil) when unknown.
func (s *Store) InboxItem(ctx context.Context, id string) (*InboxItem, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+inboxSelect+` FROM inbox_items WHERE id = ?`, id)
	item, err := scanInboxItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pushes, err := s.inboxPushes(ctx, []string{item.ID})
	if err != nil {
		return nil, err
	}
	item.Pushes = pushes[item.ID]
	return item, nil
}

// ListInbox returns inbound items, newest first, with their push records.
func (s *Store) ListInbox(ctx context.Context, filter InboxFilter) ([]InboxItem, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	where, order := `direction = 'in'`, `created_at DESC, id DESC`
	var args []any
	if filter.Before != nil {
		if filter.Surface != "" || filter.ThroughRef > 0 || filter.MissedBy != "" {
			return nil, fmt.Errorf("list inbox: a cursor pages the plain list only, not a surface's")
		}
		where += ` AND (created_at, id) < (?, ?)`
		args = append(args, filter.Before.At, filter.Before.ID)
	}
	if filter.UnreadOnly {
		where += ` AND read_at IS NULL`
	}
	if filter.ExcludeKind != "" {
		where += ` AND kind <> ?`
		args = append(args, filter.ExcludeKind)
	}
	if filter.MissedBy != "" {
		// rowid is the insertion order: a total order, unlike created_at's
		// milliseconds, so the boundary and the selection agree on ties.
		where += ` AND NOT EXISTS (SELECT 1 FROM inbox_pushes p WHERE p.item_id = inbox_items.id AND p.surface = ?)
			AND rowid > COALESCE((SELECT MAX(i.rowid) FROM inbox_items i
				JOIN inbox_pushes p ON p.item_id = i.id WHERE p.surface = ? AND p.ts < ?
					AND p.status NOT IN ('held', 'releasing')), 0)
			AND rowid <= ?`
		args = append(args, filter.MissedBy, filter.MissedBy, filter.LiveSince.UTC().Format(tsLayout), filter.MaxSeq)
		order = `rowid DESC`
	}
	if len(filter.ExcludeIDs) > 0 {
		where += ` AND id NOT IN (` + placeholders(len(filter.ExcludeIDs)) + `)`
		for _, id := range filter.ExcludeIDs {
			args = append(args, id)
		}
	}
	if filter.Surface != "" {
		pushed := `SELECT 1 FROM inbox_pushes p WHERE p.item_id = inbox_items.id AND p.surface = ? AND p.status = 'pushed'`
		args = append(args, filter.Surface)
		if filter.ThroughRef > 0 {
			pushed += ` AND p.surface_ref <> '' AND p.surface_ref NOT GLOB '*[^0-9]*' AND CAST(p.surface_ref AS INTEGER) <= ?`
			args = append(args, filter.ThroughRef)
		}
		where += ` AND EXISTS (` + pushed + `)`
		order = `(SELECT CASE WHEN p.surface_ref <> '' AND p.surface_ref NOT GLOB '*[^0-9]*'
			THEN CAST(p.surface_ref AS INTEGER) END FROM inbox_pushes p
			WHERE p.item_id = inbox_items.id AND p.surface = ?) DESC NULLS LAST, ` + order
		args = append(args, filter.Surface)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+inboxSelect+` FROM inbox_items WHERE `+where+
		` ORDER BY `+order+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list inbox: %w", err)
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

// RecordInboxPush upserts the outcome of pushing item to surface and maps
// each rendered ref back to the item. The same outcome again (status and
// rendering ref unchanged, such as more refs for a message already shown)
// keeps the push's time, which reconnect catch-up reads as its cutoff.
func (s *Store) RecordInboxPush(ctx context.Context, itemID string, push InboxPush) error {
	if push.TS == "" {
		push.TS = time.Now().UTC().Format(tsLayout)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin inbox push tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_pushes(item_id, surface, status, error_class, surface_ref, ts)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(item_id, surface) DO UPDATE SET
			status = excluded.status, error_class = excluded.error_class,
			surface_ref = excluded.surface_ref,
			ts = CASE WHEN inbox_pushes.status = excluded.status AND inbox_pushes.surface_ref IS excluded.surface_ref
				THEN inbox_pushes.ts ELSE excluded.ts END`,
		itemID, push.Surface, push.Status, nullString(push.ErrorClass), nullString(push.SurfaceRef), push.TS); err != nil {
		return fmt.Errorf("record inbox push: %w", err)
	}
	for _, ref := range append([]string{push.SurfaceRef}, push.Refs...) {
		if ref == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO inbox_refs(surface, ref, item_id) VALUES (?, ?, ?)`,
			push.Surface, ref, itemID); err != nil {
			return fmt.Errorf("record inbox ref: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit inbox push: %w", err)
	}
	return nil
}

// HeldInboxItems lists the items held for surface, oldest first, with
// their push records.
func (s *Store) HeldInboxItems(ctx context.Context, surface string) ([]InboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+inboxSelect+` FROM inbox_items
		WHERE EXISTS (SELECT 1 FROM inbox_pushes p WHERE p.item_id = inbox_items.id AND p.surface = ? AND p.status = ?)
		ORDER BY rowid ASC`, surface, PushHeld)
	if err != nil {
		return nil, fmt.Errorf("held inbox items: %w", err)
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

// HeldInboxCount is how many items are held for surface.
func (s *Store) HeldInboxCount(ctx context.Context, surface string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_pushes WHERE surface = ? AND status = ?`,
		surface, PushHeld).Scan(&n); err != nil {
		return 0, fmt.Errorf("held inbox count: %w", err)
	}
	return n, nil
}

// ClaimHeldInboxPush moves one held push to releasing and reports whether
// this caller did: the one transition every release trigger races for, so
// an item held once is released once.
func (s *Store) ClaimHeldInboxPush(ctx context.Context, itemID, surface string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_pushes SET status = ?, ts = ?
		WHERE item_id = ? AND surface = ? AND status = ?`,
		PushReleasing, time.Now().UTC().Format(tsLayout), itemID, surface, PushHeld)
	if err != nil {
		return false, fmt.Errorf("claim held inbox push: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ResetReleasingInboxPushes returns every releasing push to held: run at
// startup, it recovers a release the previous daemon stopped in the middle
// of. Returns how many it reset.
func (s *Store) ResetReleasingInboxPushes(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_pushes SET status = ? WHERE status = ?`, PushHeld, PushReleasing)
	if err != nil {
		return 0, fmt.Errorf("reset releasing inbox pushes: %w", err)
	}
	return res.RowsAffected()
}

// InboxItemBySurfaceRef finds the item a surface rendered as ref (for a
// Telegram reply-to, the message_id of any chunk). (nil, nil) when unknown.
func (s *Store) InboxItemBySurfaceRef(ctx context.Context, surface, ref string) (*InboxItem, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT item_id FROM inbox_refs WHERE surface = ? AND ref = ?`,
		surface, ref).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inbox item by surface ref: %w", err)
	}
	return s.InboxItem(ctx, id)
}

// InboxThreadRef returns the surface_ref of the earliest item on correlation
// id cid that surface rendered, so a later item on the same thread can reply
// to it. "" when the thread has not been rendered there.
func (s *Store) InboxThreadRef(ctx context.Context, cid, surface string) (string, error) {
	if cid == "" {
		return "", nil
	}
	var ref sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT p.surface_ref FROM inbox_items i
		JOIN inbox_pushes p ON p.item_id = i.id
		WHERE i.correlation_id = ? AND p.surface = ? AND p.status = 'pushed' AND p.surface_ref IS NOT NULL
		ORDER BY i.created_at ASC LIMIT 1`, cid, surface).Scan(&ref)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("inbox thread ref: %w", err)
	}
	return ref.String, nil
}

// UnrepliedInboxAsks returns the human's unreplied items for ask cid: the
// ones that change when the ask closes or moves.
func (s *Store) UnrepliedInboxAsks(ctx context.Context, cid string) ([]InboxItem, error) {
	return s.unrepliedInboxAsks(ctx, ` AND correlation_id = ?`, cid)
}

// AllUnrepliedInboxAsks returns every ask item the human has neither replied
// to nor seen resolved,
// newest first, whatever its read state. Whether each can still be answered
// is the tracker's call (service.Inbox.OpenAsks).
func (s *Store) AllUnrepliedInboxAsks(ctx context.Context) ([]InboxItem, error) {
	return s.unrepliedInboxAsks(ctx, ` AND resolved_at IS NULL`)
}

// UnresolvedOutboundAsks returns the human's own sends (tracked as asks) that
// have no outcome recorded yet, newest first; cid "" means every one.
func (s *Store) UnresolvedOutboundAsks(ctx context.Context, cid string) ([]InboxItem, error) {
	where, args := ` AND correlation_id != ''`, []any{InboxOut}
	if cid != "" {
		where, args = ` AND correlation_id = ?`, append(args, cid)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+inboxSelect+` FROM inbox_items
		WHERE direction = ? AND kind = 'ask' AND resolved_at IS NULL`+where+`
		ORDER BY created_at DESC, rowid DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("unresolved outbound asks %q: %w", cid, err)
	}
	defer rows.Close()
	var out []InboxItem
	for rows.Next() {
		item, err := scanInboxItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *item)
	}
	return out, rows.Err()
}

// HasInboxAnswer reports whether an agent's answer to ask cid reached the
// human's inbox.
func (s *Store) HasInboxAnswer(ctx context.Context, cid string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM inbox_items
		WHERE direction = ? AND kind = 'answer' AND correlation_id = ?`, InboxIn, cid).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("inbox answer %s: %w", cid, err)
	}
	return n > 0, nil
}

// HasBareAckForOutbound recognizes accepted bare-ack closure evidence for an
// unresolved outbound ask. Inspect every terminal row before checking identity:
// filtering by asker/reason first would hide contradictory evidence. It reads
// no reply bodies and never identifies a responder or current execution.
func (s *Store) HasBareAckForOutbound(ctx context.Context, cid, asker string) (bool, error) {
	if cid == "" || asker == "" {
		return false, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind, status, from_peer_id,
  CASE WHEN json_valid(detail_json) THEN json_extract(detail_json, '$.close_reason') END
  FROM delivery_traces WHERE trace_id = ? AND stage = 'closed'`, cid)
	if err != nil {
		return false, fmt.Errorf("bare ack evidence: %w", err)
	}
	defer rows.Close()
	found, consistent := false, true
	for rows.Next() {
		var kind, status string
		var from, reason sql.NullString
		if err := rows.Scan(&kind, &status, &from, &reason); err != nil {
			return false, fmt.Errorf("bare ack evidence: %w", err)
		}
		found = true
		if kind != "ask" || status != "ok" || !from.Valid || from.String != asker || !reason.Valid || reason.String != "ack" {
			consistent = false
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("bare ack evidence: %w", err)
	}
	return found && consistent, nil
}

func (s *Store) unrepliedInboxAsks(ctx context.Context, where string, args ...any) ([]InboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+inboxSelect+` FROM inbox_items
		WHERE direction = ? AND kind = 'ask' AND replied_at IS NULL`+where+`
		ORDER BY created_at DESC, rowid DESC`, append([]any{InboxIn}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("unreplied inbox asks %v: %w", args, err)
	}
	defer rows.Close()
	var out []InboxItem
	for rows.Next() {
		item, err := scanInboxItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *item)
	}
	return out, rows.Err()
}

// MarkInboxRead sets read_at once; changed is false when it was already read.
func (s *Store) MarkInboxRead(ctx context.Context, id, surface string) (changed bool, err error) {
	if surface == ReadByRecipient {
		// Only MarkOutboundRead writes the receipt (#1485).
		return false, fmt.Errorf("mark inbox read: surface %q is reserved for the recipient's receipt", surface)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_items SET read_at = ?, read_surface = ?
		WHERE id = ? AND read_at IS NULL`, time.Now().UTC().Format(tsLayout), surface, id)
	if err != nil {
		return false, fmt.Errorf("mark inbox read: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReadByRecipient is the read_surface of the human's own message once its
// agent read it: the read receipt of mail.
const ReadByRecipient = "recipient"

// MarkOutboundRead records that the agent read the human's own message sent
// as delivery traceID: its read receipt. It returns the item's id; changed is
// false when it was already read by its agent or there is no such item. A
// read the human's own surface recorded on it is replaced: that is not the
// receipt.
//
// The receipt is also the send's delivery: its trace records
// StageRecipientRead, in the same transaction, from the human to the
// item's recipient, so a trace reader (the Wire) settles a doubted send
// exactly when the item does (#1442).
func (s *Store) MarkOutboundRead(ctx context.Context, traceID string) (id string, changed bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("mark outbound %s read: %w", traceID, err)
	}
	defer func() { _ = tx.Rollback() }()
	var kind string
	var to, from sql.NullString
	err = tx.QueryRowContext(ctx, `UPDATE inbox_items SET read_at = ?, read_surface = ?
		WHERE trace_id = ? AND direction = ? AND COALESCE(read_surface, '') != ? RETURNING id, trace_kind, to_peer_id, from_peer_id`,
		time.Now().UTC().Format(tsLayout), ReadByRecipient, traceID, InboxOut, ReadByRecipient).Scan(&id, &kind, &to, &from)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("mark outbound %s read: %w", traceID, err)
	}
	// The trace keeps the kind it began as: an ask turned into mail
	// (OutboundAskToMail) still reads as its ask on the Wire.
	var first sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM delivery_traces WHERE trace_id = ? ORDER BY seq LIMIT 1`, traceID).Scan(&first); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("mark outbound %s read: %w", traceID, err)
	}
	if first.String != "" {
		kind = first.String
	}
	if err := recordTrace(ctx, tx, traceID, kind, StageRecipientRead, "ok", traceID, to.String, from.String, map[string]any{"item_id": id}); err != nil {
		return "", false, fmt.Errorf("mark outbound %s read: %w", traceID, err)
	}
	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("mark outbound %s read: %w", traceID, err)
	}
	return id, true, nil
}

// StageRecipientRead is the delivery-trace stage of a read receipt on the
// human's own send: its recipient read it, so it was delivered.
const StageRecipientRead = "recipient_read"

// OutboundAskToMail turns the human's own unresolved send of ask cid into
// mail (the mail model's one-time step): it stays on its thread, and reads
// as sent or read instead of waiting for a reply.
func (s *Store) OutboundAskToMail(ctx context.Context, cid string) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_items SET kind = 'notify', trace_kind = 'notify'
		WHERE direction = ? AND kind = 'ask' AND correlation_id = ? AND resolved_at IS NULL`, InboxOut, cid)
	if err != nil {
		return 0, fmt.Errorf("outbound ask %s to mail: %w", cid, err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// InboxReply is what the human answered an item with: where, their words (or
// the chosen option's title) and the option's id. Text and OptionID may be
// empty.
type InboxReply struct {
	Surface, Text, OptionID string
}

// MarkInboxReplied sets replied_at once (and read_at if still unread), with
// the reply; changed is false when it was already replied.
func (s *Store) MarkInboxReplied(ctx context.Context, id string, reply InboxReply) (changed bool, err error) {
	now := time.Now().UTC().Format(tsLayout)
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_items SET replied_at = ?, reply_surface = ?,
		reply_text = ?, reply_option_id = ?,
		read_at = COALESCE(read_at, ?), read_surface = COALESCE(read_surface, ?)
		WHERE id = ? AND replied_at IS NULL`, now, reply.Surface, nullString(reply.Text), nullString(reply.OptionID),
		now, reply.Surface, id)
	if err != nil {
		return false, fmt.Errorf("mark inbox replied: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) inboxPushes(ctx context.Context, ids []string) (map[string][]InboxPush, error) {
	out := map[string][]InboxPush{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `SELECT item_id, surface, status, error_class, surface_ref, ts
		FROM inbox_pushes WHERE item_id IN (`+placeholders(len(ids))+`) ORDER BY ts`, args...)
	if err != nil {
		return nil, fmt.Errorf("inbox pushes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var itemID string
		var p InboxPush
		var errorClass, ref sql.NullString
		if err := rows.Scan(&itemID, &p.Surface, &p.Status, &errorClass, &ref, &p.TS); err != nil {
			return nil, err
		}
		p.ErrorClass, p.SurfaceRef = errorClass.String, ref.String
		out[itemID] = append(out[itemID], p)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanInboxItem(row rowScanner) (*InboxItem, error) {
	var item InboxItem
	var fromID, toID, cid, question, readAt, readSurface, repliedAt, replySurface, replyText, replyOption, inReplyTo sql.NullString
	var resolvedAt, resolution, resolvedBy, resolutionReason sql.NullString
	var attachments string
	var uncertain sql.NullString
	if err := row.Scan(&item.ID, &item.Direction, &item.Kind, &item.TraceID, &item.TraceKind,
		&fromID, &item.FromName, &toID, &item.ToName, &cid, &item.Priority, &item.Text,
		&attachments, &question, &item.CreatedAt, &readAt, &readSurface, &repliedAt, &replySurface, &replyText, &replyOption, &inReplyTo,
		&resolvedAt, &resolution, &resolvedBy, &resolutionReason, &uncertain); err != nil {
		return nil, err
	}
	item.FromPeerID, item.ToPeerID, item.CorrelationID = fromID.String, toID.String, cid.String
	item.ReadAt, item.ReadSurface = readAt.String, readSurface.String
	// The agent's own read receipt settles the doubt; the trace keeps it.

	item.RepliedAt, item.ReplySurface = repliedAt.String, replySurface.String
	item.ReplyText, item.ReplyOptionID = replyText.String, replyOption.String
	item.InReplyTo = inReplyTo.String
	item.ResolvedAt, item.Resolution = resolvedAt.String, resolution.String
	item.ResolvedBy, item.ResolutionReason = resolvedBy.String, resolutionReason.String
	// The doubt holds until something settles it: the agent's own read
	// receipt, or the item's resolution (a delegated ask answered). The
	// trace keeps it either way.
	if uncertain.Valid && item.ReadSurface != ReadByRecipient && item.Resolution == "" {
		item.Delivery, item.DeliveryWarning = DeliveryUncertain, uncertain.String
	}
	if err := json.Unmarshal([]byte(attachments), &item.Attachments); err != nil {
		return nil, fmt.Errorf("decode inbox attachments: %w", err)
	}
	if question.Valid && question.String != "" {
		if err := json.Unmarshal([]byte(question.String), &item.Question); err != nil {
			return nil, fmt.Errorf("decode inbox question: %w", err)
		}
	}
	return &item, nil
}

// inboxRetention: an item is a record, with its push outcomes and surface
// refs; its text is content.
var inboxRetention = tableRetention{
	tables: []string{"inbox_items", "inbox_pushes", "inbox_refs"},
	rules: func(c retentionCutoffs) (records, content []sweepRule) {
		if c.records != "" {
			records = append(records,
				sweepRule{name: "inbox_items.delete", table: "inbox_items", where: "created_at < ?", args: []any{c.records}},
				sweepRule{name: "inbox_pushes.delete", table: "inbox_pushes", where: "item_id NOT IN (SELECT id FROM inbox_items)"},
				sweepRule{name: "inbox_refs.delete", table: "inbox_refs", where: "item_id NOT IN (SELECT id FROM inbox_items)"})
		}
		if c.content != "" {
			content = append(content, sweepRule{name: "inbox_items.strip", table: "inbox_items",
				where: "created_at < ? AND (text != '' OR attachments_json != '[]' OR question_json IS NOT NULL OR reply_text IS NOT NULL OR resolution_reason IS NOT NULL)",
				set:   "text = '', attachments_json = '[]', question_json = NULL, reply_text = NULL, resolution_reason = NULL", args: []any{c.content}})
		}
		return records, content
	},
}

// ResolveInboxItem records that something other than the human closed item id
// (#732): resolution is "withdrawn" or "resolved". The item counts as read
// from then on (read_surface "sender" when it was unread), so it leaves the
// unread list; it stays in history. An item already resolved or replied to is
// left alone: changed is false.
func (s *Store) ResolveInboxItem(ctx context.Context, id, resolution, by, reason string) (changed bool, err error) {
	now := time.Now().UTC().Format(tsLayout)
	res, err := s.db.ExecContext(ctx, `UPDATE inbox_items SET resolved_at = ?, resolution = ?, resolved_by = ?, resolution_reason = ?,
		read_surface = CASE WHEN read_at IS NULL THEN ? ELSE read_surface END, read_at = COALESCE(read_at, ?)
		WHERE id = ? AND resolved_at IS NULL AND replied_at IS NULL`,
		now, resolution, nullString(by), nullString(reason), readSurfaceFor(by), now, id)
	if err != nil {
		return false, fmt.Errorf("resolve inbox item %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// InboxItemByTrace finds the inbound item a delivery stored (its trace id is
// the notify's delivery id). (nil, nil) when there is none.
func (s *Store) InboxItemByTrace(ctx context.Context, traceID string) (*InboxItem, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM inbox_items WHERE trace_id = ? AND direction = ? ORDER BY created_at LIMIT 1`,
		traceID, InboxIn).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inbox item by trace %s: %w", traceID, err)
	}
	return s.InboxItem(ctx, id)
}

// OutboundItemByTrace finds the human's own sent item for a delivery (its
// trace id is the send's delivery id). (nil, nil) when there is none.
func (s *Store) OutboundItemByTrace(ctx context.Context, traceID string) (*InboxItem, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM inbox_items WHERE trace_id = ? AND direction = ? ORDER BY created_at LIMIT 1`,
		traceID, InboxOut).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("outbound item by trace %s: %w", traceID, err)
	}
	return s.InboxItem(ctx, id)
}

// InboxItemRef is the message item id is anchored at on surface: the first
// one it was pushed (or sent from) as. "" when it has none there.
func (s *Store) InboxItemRef(ctx context.Context, id, surface string) (string, error) {
	var ref sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT surface_ref FROM inbox_pushes
		WHERE item_id = ? AND surface = ? AND status = 'pushed' AND surface_ref IS NOT NULL LIMIT 1`, id, surface).Scan(&ref)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("inbox item ref %s: %w", id, err)
	}
	return ref.String, nil
}

// InboxRefs returns every message surface rendered item id as.
func (s *Store) InboxRefs(ctx context.Context, id, surface string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ref FROM inbox_refs WHERE item_id = ? AND surface = ? ORDER BY CAST(ref AS INTEGER), ref`, id, surface)
	if err != nil {
		return nil, fmt.Errorf("inbox refs %s: %w", id, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// readSurfaceFor is what a resolution records as the item's read surface when
// the human had not read it: the daemon for its own closes, else the sender.
func readSurfaceFor(by string) string {
	if by == "daemon" {
		return "daemon"
	}
	return "sender"
}

// stampClock mints a table's created_at so that every row is after the
// last (#844). Inbox items and peer messages are ordered by (created_at, id)
// everywhere, in the conversation's index, its merge and its page cursors,
// and ids are random: two rows in the same millisecond would list in random
// order. A stamp that is not after the last becomes the last plus a
// millisecond. The last is read from the table once, so the order holds
// across restarts. One clock per table: rows of different tables share a
// millisecond only across sources, which the merge orders by id prefix.
type stampClock struct {
	mu   sync.Mutex
	last string
	read bool
}

// next is the next created_at for table (its name is code's, never input).
func (c *stampClock) next(ctx context.Context, db *sql.DB, table string, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.read {
		var last sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM `+table).Scan(&last); err == nil {
			c.last = last.String
			c.read = true
		}
	}
	stamp := now.UTC().Format(tsLayout)
	if stamp <= c.last {
		if prev, err := time.Parse(time.RFC3339Nano, c.last); err == nil {
			stamp = prev.Add(time.Millisecond).Format(tsLayout)
		}
	}
	if stamp > c.last {
		c.last = stamp
	}
	return stamp
}

// RemoteNames are the agents on other machines the inbox has recorded, by
// their remote: id, each with the newest name recorded for it (its display
// name, without the @machine some records add).
func (s *Store) RemoteNames(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM (
		SELECT from_peer_id AS id, from_name AS name, created_at FROM inbox_items WHERE from_peer_id LIKE 'remote:%'
		UNION ALL
		SELECT to_peer_id, to_name, created_at FROM inbox_items WHERE to_peer_id LIKE 'remote:%'
	) ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("remote names: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if name != "" {
			out[id] = name
		}
	}
	return out, rows.Err()
}

// OnceDone reports whether the one-time step key has run on this store
// (daemon_meta, key "once:"+key).
func (s *Store) OnceDone(ctx context.Context, key string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM daemon_meta WHERE key = ?`, "once:"+key).Scan(&n); err != nil {
		return false, fmt.Errorf("one-time step %s: %w", key, err)
	}
	return n > 0, nil
}

// MarkOnceDone records that the one-time step key has run, when it finished.
func (s *Store) MarkOnceDone(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO daemon_meta(key, value) VALUES (?, ?)`,
		"once:"+key, time.Now().UTC().Format(tsLayout)); err != nil {
		return fmt.Errorf("mark one-time step %s: %w", key, err)
	}
	return nil
}
