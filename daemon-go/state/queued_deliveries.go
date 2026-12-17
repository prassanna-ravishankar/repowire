package state

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// DeliveryKind is "ask" or "notify" — matches the Python Literal.
type DeliveryKind string

const (
	DeliveryAsk    DeliveryKind = "ask"
	DeliveryNotify DeliveryKind = "notify"
)

// QueuedDelivery mirrors the Python QueuedDelivery dataclass row-for-row. It is
// the durable, capped, delete-on-drain delivery queue entry for polling peers.
type QueuedDelivery struct {
	DeliveryID        string
	PeerID            string
	RepowireSessionID *string
	Kind              DeliveryKind
	FromPeerID        *string
	FromPeerName      string
	ToPeerName        string
	CorrelationID     *string
	Text              string
	// CreatedAt and ExpiresAt are stored verbatim as the ISO-8601 strings the
	// Python store writes; string comparison on them must remain lexicographic.
	CreatedAt   string
	ExpiresAt   string
	Attachments []map[string]any
	Metadata    map[string]any
}

// TraceID is the trace a queued row's delivery history goes on: its ask's
// correlation trace for an ask (where the queue journals its exits, and the
// Wire reads it), else its delivery id.
func (d QueuedDelivery) TraceID() string {
	if d.Kind == DeliveryAsk && d.CorrelationID != nil && *d.CorrelationID != "" {
		return *d.CorrelationID
	}
	return d.DeliveryID
}

func newDeliveryID() (string, error) {
	var b [16]byte // 128 bits: a receiver dedupes on it (#1366)
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "qd-" + hex.EncodeToString(b[:]), nil
}

// EnqueueDelivery appends one delivery, evicting expired rows first and
// enforcing the per-peer cap afterwards. It returns nil (no error) when the
// store is disabled (cap or ttl <= 0), matching the Python early-return.
//
// ttlSeconds and maxPerPeer are passed per call (the Python store holds them as
// instance config); the daemon supplies its configured values.
func (s *Store) EnqueueDelivery(
	ctx context.Context,
	d QueuedDelivery,
	ttlSeconds float64,
	maxPerPeer int,
	now time.Time,
) (*QueuedDelivery, error) {
	return s.enqueue(ctx, d, ttlSeconds, maxPerPeer, now, false)
}

// ClaimDelivery is a single consumer's take of a peer's head row (an ACP
// peer's inbox, #1433): in one transaction it marks the oldest unexpired,
// unparked row claimed by token and returns it, leaving it in place until
// the consumer deletes it (DeleteDelivery) once it is handed over. A row
// that never is stays where it was: ReleaseClaim, or ReleaseStaleClaims by
// the next consumer. A head claimed under another token is busy: nil. The
// head claimed under token itself comes again (its delete failed).
func (s *Store) ClaimDelivery(ctx context.Context, peerID, token string, now time.Time) (*QueuedDelivery, error) {
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := formatISO(now.UTC())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin claim tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteExpiredTx(ctx, tx, cutoff); err != nil {
		return nil, err
	}
	// The head in insertion order (rowid), not by created_at: a send whose
	// timestamp was taken before another's commit never jumps it (#1433
	// review).
	rows, err := selectForPeerTx(ctx, tx, peerID, cutoff, 1, "rowid ASC")
	if err != nil {
		return nil, err
	}
	var d QueuedDelivery
	claimed := false
	if len(rows) > 0 {
		d = rows[0]
		if held, _ := d.Metadata[claimKey].(string); held == "" || held == token {
			if _, err := tx.ExecContext(ctx, `UPDATE queued_deliveries
				SET metadata_json = json_set(`+validMetadata+`, '$.`+claimKey+`', ?, '$.`+claimedAtKey+`', ?)
				WHERE delivery_id = ?`, token, cutoff, d.DeliveryID); err != nil {
				return nil, fmt.Errorf("claim delivery %s: %w", d.DeliveryID, err)
			}
			claimed = true
		}
	}
	// Committed whether or not a row was claimed: the expiry sweep stands.
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit claim: %w", err)
	}
	if !claimed {
		return nil, nil
	}
	if d.Metadata == nil {
		d.Metadata = map[string]any{}
	}
	d.Metadata[claimKey] = token
	return &d, nil
}

// claimKey is the metadata field ClaimDelivery sets, claimedAtKey when.
const (
	claimKey     = "claim"
	claimedAtKey = "claimed_at"
	// claimGrace is how long a claim keeps its row from the expiry sweep.
	claimGrace = 10 * time.Minute
)

// freshClaim selects rows claimed within claimGrace of the sweep's cutoff
// (its one argument, claimCutoff).
const freshClaim = `json_extract(` + validMetadata + `, '$.` + claimKey + `') IS NOT NULL
	AND COALESCE(json_extract(` + validMetadata + `, '$.` + claimedAtKey + `'), '') > ?`

// takeable selects rows the expiry sweep keeps at its cutoff (two arguments:
// the cutoff, then claimCutoff of it): not yet expired, or claimed within
// claimGrace, so a handoff in progress still counts. It is the exact
// negation of the sweep's delete predicate, so the queue reads one way.
const takeable = `(expires_at > ? OR (` + freshClaim + `))`

func claimCutoff(cutoffISO string) string {
	t, err := time.Parse(isoLayout, cutoffISO)
	if err != nil {
		return cutoffISO
	}
	return formatISO(t.Add(-claimGrace))
}

// ReleaseClaim gives back a row token claimed and never handed over, in
// place.
func (s *Store) ReleaseClaim(ctx context.Context, deliveryID, token string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE queued_deliveries
		SET metadata_json = json_remove(`+validMetadata+`, '$.`+claimKey+`', '$.`+claimedAtKey+`')
		WHERE delivery_id = ? AND json_extract(`+validMetadata+`, '$.`+claimKey+`') = ?`, deliveryID, token)
	if err != nil {
		return fmt.Errorf("release delivery %s: %w", deliveryID, err)
	}
	return nil
}

// SweepExpired removes every expired row not held, recording each one's
// exit, as every queue read does first: a reader that settles asks by their
// traces sweeps before it reads them (#1470).
func (s *Store) SweepExpired(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin sweep tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteExpiredTx(ctx, tx, formatISO(now.UTC())); err != nil {
		return err
	}
	return tx.Commit()
}

// HoldDelivery claims row deliveryID under token while its replayed frame
// awaits a receipt (#1470): the expiry sweep, the per-peer cap and a loss
// spare it for claimGrace, so the row leaves the queue once, by the hold's
// own decision: deleted when taken (DeleteDelivery), else given back
// (ReleaseClaim) to expire or go again. A hold whose taker is gone goes
// stale after claimGrace. A replay that holds a row again (a new connection)
// takes the claim over, so the earlier hold's release changes nothing. It
// reports whether the row is still queued and unexpired.
func (s *Store) HoldDelivery(ctx context.Context, deliveryID, token string, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now()
	}
	at := formatISO(now.UTC())
	res, err := s.db.ExecContext(ctx, `UPDATE queued_deliveries
		SET metadata_json = json_set(`+validMetadata+`, '$.`+claimKey+`', ?, '$.`+claimedAtKey+`', ?)
		WHERE delivery_id = ? AND expires_at > ?`, token, at, deliveryID, at)
	if err != nil {
		return false, fmt.Errorf("hold delivery %s: %w", deliveryID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleaseStaleClaims gives back the peer's rows claimed under any token but
// token: a consumer that takes over the peer's inbox (a restart, the next
// daemon) runs them first again, in their places.
func (s *Store) ReleaseStaleClaims(ctx context.Context, peerID, token string) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE queued_deliveries
		SET metadata_json = json_remove(`+validMetadata+`, '$.`+claimKey+`', '$.`+claimedAtKey+`')
		WHERE peer_id = ? AND COALESCE(json_extract(`+validMetadata+`, '$.`+claimKey+`'), ?) != ?`, peerID, token, token)
	if err != nil {
		return 0, fmt.Errorf("release stale claims for %s: %w", peerID, err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ErrInboxFull is AppendDelivery's refusal at the peer's cap.
var ErrInboxFull = errors.New("the agent's inbox is full")

// AppendDelivery is EnqueueDelivery for a peer whose queue is its only
// inbox (an ACP peer, #1433): at the cap it refuses the new row with
// ErrInboxFull instead of dropping the oldest, so a delivery once accepted
// is never dropped for a later one.
func (s *Store) AppendDelivery(ctx context.Context, d QueuedDelivery, ttlSeconds float64, maxPerPeer int, now time.Time) (*QueuedDelivery, error) {
	return s.enqueue(ctx, d, ttlSeconds, maxPerPeer, now, true)
}

func (s *Store) enqueue(ctx context.Context, d QueuedDelivery, ttlSeconds float64, maxPerPeer int, now time.Time, refuseFull bool) (*QueuedDelivery, error) {
	if maxPerPeer <= 0 || ttlSeconds <= 0 {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	// A caller that already traces the delivery keeps its id, so the queue
	// and the trace ledger name the same delivery.
	id := d.DeliveryID
	if id == "" {
		var err error
		if id, err = newDeliveryID(); err != nil {
			return nil, fmt.Errorf("mint delivery id: %w", err)
		}
	}

	out := d
	out.DeliveryID = id
	out.CreatedAt = formatISO(now)
	out.ExpiresAt = formatISO(now.Add(time.Duration(ttlSeconds * float64(time.Second))))
	if out.Attachments == nil {
		out.Attachments = []map[string]any{}
	}
	if out.Metadata == nil {
		out.Metadata = map[string]any{}
	}

	attachmentsJSON, err := json.Marshal(out.Attachments)
	if err != nil {
		return nil, fmt.Errorf("marshal attachments: %w", err)
	}
	metadataJSON, err := json.Marshal(out.Metadata)
	if err != nil {
		return nil, fmt.Errorf("marshal metadata: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin enqueue tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := deleteExpiredTx(ctx, tx, out.CreatedAt); err != nil {
		return nil, err
	}
	// What the queue counts toward the cap: every row, or for a dropping
	// queue only the rows held for a frame in flight, which the cap never
	// drops. Full of either, the new row would not be kept: it is refused,
	// never acknowledged and then dropped (#1470).
	full, args := `SELECT COUNT(*) FROM queued_deliveries WHERE peer_id = ?`, []any{out.PeerID}
	if !refuseFull {
		full, args = full+` AND `+freshClaim, append(args, claimCutoff(out.CreatedAt))
	}
	var n int
	if err := tx.QueryRowContext(ctx, full, args...).Scan(&n); err != nil {
		return nil, fmt.Errorf("count queued deliveries: %w", err)
	}
	if n >= maxPerPeer {
		return nil, ErrInboxFull
	}

	const insert = `INSERT INTO queued_deliveries(
		delivery_id, peer_id, repowire_session_id, kind, from_peer_id,
		from_peer_name, to_peer_name, correlation_id, text,
		attachments_json, metadata_json, created_at, expires_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, insert,
		out.DeliveryID,
		out.PeerID,
		strOrNil(out.RepowireSessionID),
		string(out.Kind),
		strOrNil(out.FromPeerID),
		out.FromPeerName,
		out.ToPeerName,
		strOrNil(out.CorrelationID),
		out.Text,
		string(attachmentsJSON),
		string(metadataJSON),
		out.CreatedAt,
		out.ExpiresAt,
	); err != nil {
		return nil, fmt.Errorf("insert queued delivery: %w", err)
	}

	if err := enforceCapTx(ctx, tx, out.PeerID, maxPerPeer, out.CreatedAt); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit enqueue: %w", err)
	}
	return &out, nil
}

// DrainDeliveries returns and deletes unexpired deliveries for one peer, oldest
// first. This is the flush-on-connect query: peers drain their queue when they
// reconnect. Returns at most maxResults rows.
func (s *Store) DrainDeliveries(
	ctx context.Context,
	peerID string,
	maxResults int,
	now time.Time,
) ([]QueuedDelivery, error) {
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := formatISO(now.UTC())
	limit := maxResults
	if limit <= 0 {
		return nil, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin drain tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := deleteExpiredTx(ctx, tx, cutoff); err != nil {
		return nil, err
	}

	out, err := selectForPeerTx(ctx, tx, peerID, cutoff, limit)
	if err != nil {
		return nil, err
	}

	for _, d := range out {
		if _, err := removeQueuedTx(ctx, tx, QueueDequeued, "", "delivery_id = ?", d.DeliveryID); err != nil {
			return nil, fmt.Errorf("drain delivery %s: %w", d.DeliveryID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit drain: %w", err)
	}
	return out, nil
}

// DrainReadable is DrainDeliveries for a reader that cannot take every row:
// in one transaction it walks the peer's unexpired, unparked rows in order,
// leaves each one held reports (a replayed frame awaiting its receipt), parks
// each one unreadable reports (with the size it gives), and drains up to
// maxResults of the rest. A row is never handed out unchecked, and if
// parking fails nothing is drained. It returns the drained rows and the rows
// this call parked.
func (s *Store) DrainReadable(
	ctx context.Context,
	peerID string,
	maxResults int,
	now time.Time,
	held func(QueuedDelivery) bool,
	unreadable func(QueuedDelivery) (size int, bad bool),
) (drained, parked []QueuedDelivery, err error) {
	if now.IsZero() {
		now = time.Now()
	}
	if maxResults <= 0 {
		return nil, nil, nil
	}
	cutoff := formatISO(now.UTC())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin drain tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteExpiredTx(ctx, tx, cutoff); err != nil {
		return nil, nil, err
	}
	// Every eligible row, so parked ones never shrink the batch; the
	// per-peer cap bounds how many there are.
	rows, err := selectForPeerTx(ctx, tx, peerID, cutoff, -1)
	if err != nil {
		return nil, nil, err
	}
	for _, d := range rows {
		if len(drained) == maxResults {
			break
		}
		if held != nil && held(d) {
			continue
		}
		if size, bad := unreadable(d); bad {
			if _, err := parkTx(ctx, tx, d.DeliveryID, size); err != nil {
				return nil, nil, err
			}
			parked = append(parked, d)
			continue
		}
		if _, err := removeQueuedTx(ctx, tx, QueueDequeued, "", "delivery_id = ?", d.DeliveryID); err != nil {
			return nil, nil, fmt.Errorf("drain delivery %s: %w", d.DeliveryID, err)
		}
		drained = append(drained, d)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit drain: %w", err)
	}
	return drained, parked, nil
}

// ListDeliveries returns unexpired deliveries for one peer without deleting
// them (it still evicts expired rows as a side effect, matching Python).
func (s *Store) ListDeliveries(
	ctx context.Context,
	peerID string,
	maxResults int,
	now time.Time,
) ([]QueuedDelivery, error) {
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := formatISO(now.UTC())
	limit := maxResults
	if limit <= 0 {
		return nil, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin list tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := deleteExpiredTx(ctx, tx, cutoff); err != nil {
		return nil, err
	}

	out, err := selectForPeerTx(ctx, tx, peerID, cutoff, limit)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit list: %w", err)
	}
	return out, nil
}

// DeleteDelivery removes one queued delivery by id once it has been handed to
// the peer (the replayed frame is on the wire), returning whether a row was
// deleted. A traced notify records it as dequeued.
func (s *Store) DeleteDelivery(ctx context.Context, deliveryID string) (bool, error) {
	n, err := s.removeQueued(ctx, QueueDequeued, "", "delivery_id = ?", deliveryID)
	if err != nil {
		return false, fmt.Errorf("delete delivery %s: %w", deliveryID, err)
	}
	return n > 0, nil
}

// DropDelivery removes one queued delivery by id without handing it over,
// recording it as dropped for reason: an ask copy whose ask closed or moved
// while it waited. It returns whether a row was removed.
func (s *Store) DropDelivery(ctx context.Context, deliveryID, reason string) (bool, error) {
	n, err := s.removeQueued(ctx, QueueDropped, reason, "delivery_id = ?", deliveryID)
	if err != nil {
		return false, fmt.Errorf("drop delivery %s: %w", deliveryID, err)
	}
	return n > 0, nil
}

// ParkDelivery marks a queued delivery that no peer could read (its frame is
// over the read limit) as parked, with its encoded size, so replays skip it
// and it is journaled once (rfcs/text-limits.md rule 3). The row is kept
// until its TTL, but listing and draining no longer return it. It reports whether this call parked it: false when it was
// already parked or is gone.
func (s *Store) ParkDelivery(ctx context.Context, deliveryID string, size int) (bool, error) {
	return parkTx(ctx, s.db, deliveryID, size)
}

func parkTx(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, deliveryID string, size int) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE queued_deliveries
		SET metadata_json = json_set(`+validMetadata+`, '$.parked', json('true'), '$.parked_bytes', ?)
		WHERE delivery_id = ? AND `+notParked, size, deliveryID)
	if err != nil {
		return false, fmt.Errorf("park delivery %s: %w", deliveryID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// validMetadata is a row's metadata as a JSON object. An empty, malformed or
// non-object legacy value (null, an array, a string) reads as {}, as
// scanDelivery reads it: one bad row never fails the queries over its peer's
// queue, and json_set on it always takes (it leaves a non-object unchanged).
// The nested CASE keeps json_type from seeing malformed JSON.
const validMetadata = `CASE WHEN json_valid(metadata_json) THEN
	CASE WHEN json_type(metadata_json) = 'object' THEN metadata_json ELSE '{}' END
	ELSE '{}' END`

// notParked selects rows ParkDelivery has not parked.
const notParked = `COALESCE(json_extract(` + validMetadata + `, '$.parked'), 0) = 0`

func deleteExpiredTx(ctx context.Context, tx *sql.Tx, cutoffISO string) error {
	// A row claimed for a handoff in progress is not swept under it: it is
	// handed over or given back within moments, and swept after. A claim
	// older than claimGrace is one whose taker is gone (#1433 review).
	if _, err := removeQueuedTx(ctx, tx, QueueExpired, "", "expires_at <= ? AND NOT ("+freshClaim+")", cutoffISO, claimCutoff(cutoffISO)); err != nil {
		return fmt.Errorf("delete expired deliveries: %w", err)
	}
	return nil
}

// How a queued delivery left the queue. For a traced notify or any ask the
// queue records it as a stage of its trace, so the trace says what happened
// (the wire and conversation views read it).
const (
	QueueDequeued = "dequeued" // handed to the reconnected peer (replayed or drained); not a receipt
	QueueExpired  = "expired"  // its TTL passed first
	QueueDropped  = "dropped"  // removed undelivered: the per-peer cap, a peer that cannot take input, or an ask that closed or moved
	QueueLost     = "lost"     // replayed MaxReplayAttempts times and never taken
)

// MaxReplayAttempts bounds how often one row is replayed to a client that
// reports receipts: a frame it refuses or never acks every time is given up
// as lost after this many, rather than replayed forever (#1009).
const MaxReplayAttempts = 5

// ReplayAttempts is how many times d has been replayed and not taken.
func ReplayAttempts(d QueuedDelivery) int {
	n, _ := d.Metadata["replay_attempts"].(float64)
	return int(n)
}

// CountReplayAttempt records one more replay of a row whose frame went out
// and awaits its receipt.
func (s *Store) CountReplayAttempt(ctx context.Context, deliveryID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE queued_deliveries
		SET metadata_json = json_set(`+validMetadata+`, '$.replay_attempts',
			COALESCE(json_extract(`+validMetadata+`, '$.replay_attempts'), 0) + 1)
		WHERE delivery_id = ?`, deliveryID)
	if err != nil {
		return fmt.Errorf("count replay of %s: %w", deliveryID, err)
	}
	return nil
}

// LoseDelivery removes a row given up after MaxReplayAttempts, recording
// lost on its trace, and returns the exit it recorded: lost, dropped (an ask
// already settled: its copy was not why it went unanswered), or "" when it
// removed nothing. A row still held for a frame in flight stays: its hold
// decides first (#1470).
func (s *Store) LoseDelivery(ctx context.Context, deliveryID string, now time.Time) (string, error) {
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin lose tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// A row past its TTL left by expiry, whatever its replays: its exit
	// says so, in the same transaction that decides it.
	nowISO := formatISO(now.UTC())
	outcome, reason := QueueLost, "not taken after "+fmt.Sprint(MaxReplayAttempts)+" replays"
	var expired bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM queued_deliveries WHERE delivery_id = ? AND expires_at <= ?)`, deliveryID, nowISO).Scan(&expired); err != nil {
		return "", fmt.Errorf("lose delivery %s: %w", deliveryID, err)
	}
	if expired {
		outcome, reason = QueueExpired, ""
	}
	exits, n, err := removeQueuedExitsTx(ctx, tx, outcome, reason,
		"delivery_id = ? AND NOT ("+freshClaim+")", deliveryID, claimCutoff(nowISO))
	if err != nil {
		return "", fmt.Errorf("lose delivery %s: %w", deliveryID, err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit lose: %w", err)
	}
	if n == 0 {
		return "", nil
	}
	if len(exits) == 1 {
		return exits[0].stage, nil
	}
	return outcome, nil // an untraced row: nothing settled it
}

// removeQueued is removeQueuedTx in its own transaction.
func (s *Store) removeQueued(ctx context.Context, outcome, reason, where string, args ...any) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin queue removal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := removeQueuedTx(ctx, tx, outcome, reason, where, args...)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// removeQueuedTx deletes the queue rows where selects and records outcome as
// a stage of each one's trace, naming the peer the copy was for: a traced
// notify's under its delivery id, and every ask's under its correlation id
// (#1438), traced before or not (a scheduled ask is not), so how its copy
// left is always on its record. An undelivered copy of an ask whose trace
// already records its close reads dropped (ask_settled): it was not why the
// ask went unanswered.
func removeQueuedTx(ctx context.Context, tx *sql.Tx, outcome, reason, where string, args ...any) (int, error) {
	_, n, err := removeQueuedExitsTx(ctx, tx, outcome, reason, where, args...)
	return n, err
}

// removeQueuedExitsTx is removeQueuedTx returning the traced exits, each
// with the stage it recorded.
func removeQueuedExitsTx(ctx context.Context, tx *sql.Tx, outcome, reason, where string, args ...any) ([]queueExit, int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT trace_id, kind, delivery_id, peer_id, from_peer_id,
			kind = 'ask' AND EXISTS (SELECT 1 FROM delivery_traces t WHERE t.trace_id = q.trace_id AND t.stage IN ('acked', 'closed'))
		FROM (
		SELECT CASE kind WHEN 'ask' THEN correlation_id ELSE delivery_id END AS trace_id,
			kind, delivery_id, peer_id, COALESCE(from_peer_id, '') AS from_peer_id
		FROM queued_deliveries
		WHERE kind IN ('notify', 'ask') AND `+where+`) q
		WHERE trace_id IS NOT NULL AND trace_id <> ''
		  AND (kind = 'ask' OR EXISTS (SELECT 1 FROM delivery_traces t WHERE t.trace_id = q.trace_id))`, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("select %s deliveries: %w", outcome, err)
	}
	var left []queueExit
	for rows.Next() {
		var e queueExit
		if err := rows.Scan(&e.trace, &e.kind, &e.id, &e.peer, &e.from, &e.settled); err != nil {
			_ = rows.Close()
			return nil, 0, fmt.Errorf("scan %s delivery: %w", outcome, err)
		}
		left = append(left, e)
	}
	if err := rows.Close(); err != nil {
		return nil, 0, err
	}
	if err := recordExitsTx(ctx, tx, left, outcome, reason); err != nil {
		return nil, 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM queued_deliveries WHERE `+where, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("delete %s deliveries: %w", outcome, err)
	}
	n, _ := res.RowsAffected()
	return left, int(n), nil
}

// FailedDrop are the reasons a dropped copy failed to reach its peer: the
// per-peer cap made room, or the peer can no longer take input. Any other
// drop is intended (the ask moved, closed or was already settled) and is
// recorded ok, so a trace reads it as no failure.
var FailedDrop = map[string]bool{"queue_cap": true, "peer_not_addressable": true}

// queueExit is a traced queue row as it leaves: its trace, and whether its
// ask's close is already recorded.
type queueExit struct {
	trace, kind, id, peer, from string
	settled                     bool
	stage                       string // what recordExitsTx recorded
}

// recordExitsTx records outcome (with reason) on each exit's trace, and
// notes on each exit the stage it recorded.
func recordExitsTx(ctx context.Context, tx *sql.Tx, exits []queueExit, outcome, reason string) error {
	for i, e := range exits {
		stage, why := outcome, reason
		if e.settled && outcome != QueueDequeued {
			stage, why = QueueDropped, "ask_settled"
		}
		status := "fail"
		if stage == QueueDequeued || (stage == QueueDropped && !FailedDrop[why]) {
			status = "ok"
		}
		var detail map[string]any
		if why != "" {
			detail = map[string]any{"reason": why}
		}
		if err := recordTrace(ctx, tx, e.trace, e.kind, stage, status, e.id, e.peer, e.from, detail); err != nil {
			return err
		}
		exits[i].stage = stage
	}
	return nil
}

// RecordDropped records rows already taken from the queue as dropped for
// reason, under the same traces their removal used: a drain whose batch was
// withheld after it committed (the peer stopped taking input meanwhile).
func (s *Store) RecordDropped(ctx context.Context, rows []QueuedDelivery, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var exits []queueExit
	for _, d := range rows {
		e := queueExit{kind: string(d.Kind), id: d.DeliveryID, peer: d.PeerID}
		if d.FromPeerID != nil {
			e.from = *d.FromPeerID
		}
		switch {
		case d.Kind == DeliveryAsk && d.CorrelationID != nil && *d.CorrelationID != "":
			e.trace = *d.CorrelationID
		case d.Kind == DeliveryNotify:
			var traced bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM delivery_traces WHERE trace_id = ?)`, d.DeliveryID).Scan(&traced); err != nil {
				return err
			}
			if !traced {
				continue
			}
			e.trace = d.DeliveryID
		default:
			continue
		}
		exits = append(exits, e)
	}
	if err := recordExitsTx(ctx, tx, exits, QueueDropped, reason); err != nil {
		return err
	}
	return tx.Commit()
}

// enforceCapTx deletes the oldest rows beyond maxPerPeer for one peer. The
// Python keeps the newest `max` (ORDER BY created_at DESC ... OFFSET max). A
// row held for a frame in flight counts toward the cap but is not dropped
// under it: its hold decides how it leaves (#1470), and the oldest rows not
// held make room in its place.
func enforceCapTx(ctx context.Context, tx *sql.Tx, peerID string, maxPerPeer int, nowISO string) error {
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM queued_deliveries WHERE peer_id = ?`, peerID).Scan(&total); err != nil {
		return fmt.Errorf("count queued deliveries: %w", err)
	}
	if total <= maxPerPeer {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT delivery_id FROM queued_deliveries
		WHERE peer_id = ? AND NOT (`+freshClaim+`)
		ORDER BY created_at ASC, delivery_id ASC
		LIMIT ?
	`, peerID, claimCutoff(nowISO), total-maxPerPeer)
	if err != nil {
		return fmt.Errorf("select over-cap deliveries: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan over-cap id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate over-cap ids: %w", err)
	}
	_ = rows.Close()

	for _, id := range ids {
		if _, err := removeQueuedTx(ctx, tx, QueueDropped, "queue_cap", "delivery_id = ?", id); err != nil {
			return fmt.Errorf("delete over-cap delivery %s: %w", id, err)
		}
	}
	return nil
}

func selectForPeerTx(ctx context.Context, tx *sql.Tx, peerID, cutoffISO string, limit int, order ...string) ([]QueuedDelivery, error) {
	orderBy := "created_at ASC, rowid ASC"
	if len(order) > 0 {
		orderBy = order[0]
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT delivery_id, peer_id, repowire_session_id, kind, from_peer_id,
			from_peer_name, to_peer_name, correlation_id, text,
			attachments_json, metadata_json, created_at, expires_at
		FROM queued_deliveries
		WHERE peer_id = ? AND expires_at > ?
		  AND `+notParked+`
		ORDER BY `+orderBy+`
		LIMIT ?
	`, peerID, cutoffISO, limit)
	if err != nil {
		return nil, fmt.Errorf("select deliveries for peer: %w", err)
	}
	defer rows.Close()

	var out []QueuedDelivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deliveries: %w", err)
	}
	return out, nil
}

func scanDelivery(rows *sql.Rows) (QueuedDelivery, error) {
	var (
		d               QueuedDelivery
		sessionID       sql.NullString
		fromPeerID      sql.NullString
		correlationID   sql.NullString
		kind            string
		attachmentsJSON sql.NullString
		metadataJSON    sql.NullString
	)
	if err := rows.Scan(
		&d.DeliveryID,
		&d.PeerID,
		&sessionID,
		&kind,
		&fromPeerID,
		&d.FromPeerName,
		&d.ToPeerName,
		&correlationID,
		&d.Text,
		&attachmentsJSON,
		&metadataJSON,
		&d.CreatedAt,
		&d.ExpiresAt,
	); err != nil {
		return d, fmt.Errorf("scan delivery: %w", err)
	}
	d.Kind = DeliveryKind(kind)
	d.RepowireSessionID = nullStringPtr(sessionID)
	d.FromPeerID = nullStringPtr(fromPeerID)
	d.CorrelationID = nullStringPtr(correlationID)

	d.Attachments = []map[string]any{}
	if attachmentsJSON.Valid && attachmentsJSON.String != "" {
		var parsed []map[string]any
		if err := json.Unmarshal([]byte(attachmentsJSON.String), &parsed); err == nil && parsed != nil {
			d.Attachments = parsed
		}
	}
	d.Metadata = map[string]any{}
	if metadataJSON.Valid && metadataJSON.String != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(metadataJSON.String), &parsed); err == nil && parsed != nil {
			d.Metadata = parsed
		}
	}
	return d, nil
}

// DeleteDeliveriesForPeer drops every queued delivery addressed to peerID
// (a peer that can no longer take input). Returns the number removed. Each
// traced notify records it as dropped (peer_not_addressable).
func (s *Store) DeleteDeliveriesForPeer(ctx context.Context, peerID string) (int, error) {
	n, err := s.removeQueued(ctx, QueueDropped, "peer_not_addressable", "peer_id = ?", peerID)
	if err != nil {
		return 0, fmt.Errorf("delete deliveries for %s: %w", peerID, err)
	}
	return n, nil
}

var queuedDeliveryRetention = tableRetention{tables: []string{"queued_deliveries"}, exempt: "live queue with its own TTL (daemon.delivery_queue_ttl_seconds)"}

// DeliveryQueued reports whether delivery id is still waiting in the queue
// (present and not expired).
func (s *Store) DeliveryQueued(ctx context.Context, id string, now time.Time) (bool, error) {
	at := formatISO(now.UTC())
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM queued_deliveries WHERE delivery_id = ? AND `+takeable,
		id, at, claimCutoff(at)).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("queued delivery %s: %w", id, err)
	}
	return n > 0, nil
}

// AskCopyQueued reports whether peerID still has a takeable copy of ask
// correlationID in the queue (#1488): one the expiry sweep would keep at now,
// whichever transport queued it (a hook replay or an ACP inbox). The queue
// is the authority on this; the trace is only its history. A parked copy
// does not count: replay, the Stop drain and ACP claims all skip it.
func (s *Store) AskCopyQueued(ctx context.Context, correlationID, peerID string, now time.Time) (bool, error) {
	at := formatISO(now.UTC())
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM queued_deliveries WHERE peer_id = ? AND correlation_id = ? AND `+takeable+` AND `+notParked,
		peerID, correlationID, at, claimCutoff(at)).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("queued copy of %s for %s: %w", correlationID, peerID, err)
	}
	return n > 0, nil
}

// DropQueuedForAsk drops what the queue still holds for peerID about ask
// correlationID, when the ask moved away from peerID or was cancelled
// (reason), so the old holder does not receive it later. Returns the number
// dropped.
func (s *Store) DropQueuedForAsk(ctx context.Context, correlationID, peerID, reason string) (int, error) {
	n, err := s.removeQueued(ctx, QueueDropped, reason, "correlation_id = ? AND peer_id = ?", correlationID, peerID)
	if err != nil {
		return 0, fmt.Errorf("drop queued copies of %s for %s: %w", correlationID, peerID, err)
	}
	return n, nil
}

// QueuedAskToNotify turns the queued copies of ask cid into plain
// deliveries, so a recipient that is away still gets the message once the
// ask itself is closed (the mail model's one-time step for the human's own
// sends). Returns how many it changed.
func (s *Store) QueuedAskToNotify(ctx context.Context, cid string) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE queued_deliveries SET kind = ?, correlation_id = NULL
		WHERE kind = ? AND correlation_id = ?`, DeliveryNotify, DeliveryAsk, cid)
	if err != nil {
		return 0, fmt.Errorf("queued ask %s to notify: %w", cid, err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}
