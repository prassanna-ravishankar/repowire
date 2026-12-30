package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// TraceRow is one recorded delivery stage. Mirrors delivery_trace.TraceRow in
// the Python daemon: rows for one message share a trace_id and carry a
// monotonic seq so stages render in true order even when timestamps tie.
type TraceRow struct {
	TraceID    string
	DeliveryID string
	Seq        int
	Kind       string
	Stage      string
	Status     string
	PeerID     string
	FromPeerID string
	TS         string
	Detail     map[string]any
}

// RecordTrace appends one delivery-trace stage row. The per-trace seq is
// computed inside the INSERT as a scalar subquery so read+write are one atomic
// statement (no select-then-insert race for the next ordinal), exactly as the
// Python DeliveryTraceStore.record does.
//
// status defaults to "ok" when empty; deliveryID defaults to trace_id when
// empty; detail defaults to {}. peerID/fromPeerID are stored NULL when empty.
func (s *Store) RecordTrace(
	ctx context.Context,
	traceID, kind, stage, status, deliveryID, peerID, fromPeerID string,
	detail map[string]any,
) error {
	return recordTrace(ctx, s.db, traceID, kind, stage, status, deliveryID, peerID, fromPeerID, detail)
}

// execer is a *sql.DB or a *sql.Tx.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// recordTrace is RecordTrace on db, so a store write can trace inside its
// own transaction.
func recordTrace(ctx context.Context, db execer, traceID, kind, stage, status, deliveryID, peerID, fromPeerID string, detail map[string]any) error {
	if status == "" {
		status = "ok"
	}
	if deliveryID == "" {
		deliveryID = traceID
	}
	detailJSON := []byte("{}")
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return fmt.Errorf("marshal trace detail: %w", err)
		}
		detailJSON = b
	}
	ts := time.Now().UTC().Format(tsLayout)

	const q = `INSERT INTO delivery_traces(
		id, trace_id, delivery_id, seq, kind, stage, status,
		peer_id, from_peer_id, ts, detail_json
	) VALUES (
		?, ?, ?,
		(SELECT COALESCE(MAX(seq), -1) + 1 FROM delivery_traces WHERE trace_id = ?),
		?, ?, ?, ?, ?, ?, ?
	)`
	_, err := db.ExecContext(ctx, q,
		uuid.NewString(),
		traceID,
		deliveryID,
		traceID,
		kind,
		stage,
		status,
		nullString(peerID),
		nullString(fromPeerID),
		ts,
		string(detailJSON),
	)
	if err != nil {
		return fmt.Errorf("record trace stage %s: %w", stage, err)
	}
	return nil
}

// StagesFor returns all recorded stages for a trace, in seq order.
func (s *Store) StagesFor(ctx context.Context, traceID string) ([]TraceRow, error) {
	out, err := s.queryStages(ctx, `trace_id = ?`, traceID)
	if err != nil {
		return nil, fmt.Errorf("load trace stages %s: %w", traceID, err)
	}
	return out, nil
}

// queryStages is the one stage query: the rows where selects, ordered by
// trace, then seq.
func (s *Store) queryStages(ctx context.Context, where string, args ...any) ([]TraceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT trace_id, delivery_id, seq, kind, stage, status,
		       peer_id, from_peer_id, ts, detail_json
		FROM delivery_traces
		WHERE `+where+`
		ORDER BY trace_id, seq ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TraceRow
	for rows.Next() {
		tr, err := scanTraceRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate trace stages: %w", err)
	}
	return out, nil
}

// StagesForMany returns the stages of each trace in ids, seq ascending, in
// one query: the wire view loads a page of threads with it instead of one
// StagesFor per thread. A trace with no stages is absent from the map.
func (s *Store) StagesForMany(ctx context.Context, ids []string) (map[string][]TraceRow, error) {
	out := make(map[string][]TraceRow, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.queryStages(ctx, `trace_id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("load trace stages for %d traces: %w", len(ids), err)
	}
	for _, tr := range rows {
		out[tr.TraceID] = append(out[tr.TraceID], tr)
	}
	return out, nil
}

// defaultInboundStages are the terminal hook-receipt stages list_peers uses to
// derive per-peer inbound health (last_success_at / last_failure_at).
var defaultInboundStages = []string{"pane_injected", "thread_input_accepted", "injection_failed"}

// LatestStagesForPeers returns the newest ts per (peer_id, stage) for a set of
// peers in one query, keyed by [2]string{peer_id, stage}. Only present keys are
// included. When stages is empty it falls back to pane_injected/injection_failed.
// Mirrors Python latest_stages_for_peers, used to compute inbound health
// without 2N per-peer round trips.
func (s *Store) LatestStagesForPeers(
	ctx context.Context,
	peerIDs []string,
	stages ...string,
) (map[[2]string]string, error) {
	if len(stages) == 0 {
		stages = defaultInboundStages
	}
	if len(peerIDs) == 0 {
		return map[[2]string]string{}, nil
	}

	args := make([]any, 0, len(peerIDs)+len(stages))
	for _, p := range peerIDs {
		args = append(args, p)
	}
	for _, st := range stages {
		args = append(args, st)
	}
	q := fmt.Sprintf(`SELECT peer_id, stage, MAX(ts) AS ts
		FROM delivery_traces
		WHERE peer_id IN (%s) AND stage IN (%s)
		GROUP BY peer_id, stage`,
		placeholders(len(peerIDs)),
		placeholders(len(stages)),
	)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("latest stages for peers: %w", err)
	}
	defer rows.Close()

	out := make(map[[2]string]string)
	for rows.Next() {
		var (
			peerID string
			stage  string
			ts     sql.NullString
		)
		if err := rows.Scan(&peerID, &stage, &ts); err != nil {
			return nil, fmt.Errorf("scan latest stage: %w", err)
		}
		if ts.Valid {
			out[[2]string{peerID, stage}] = ts.String
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate latest stages: %w", err)
	}
	return out, nil
}

// scanTraceRow reads one delivery_traces row into a TraceRow, tolerating NULL
// peer/from_peer and corrupt detail_json (defaults to {}, matching Python).
func scanTraceRow(rows *sql.Rows) (TraceRow, error) {
	var (
		traceID    string
		deliveryID sql.NullString
		seq        int
		kind       string
		stage      string
		status     string
		peerID     sql.NullString
		fromPeerID sql.NullString
		ts         string
		detailJSON string
	)
	if err := rows.Scan(&traceID, &deliveryID, &seq, &kind, &stage, &status,
		&peerID, &fromPeerID, &ts, &detailJSON); err != nil {
		return TraceRow{}, fmt.Errorf("scan trace row: %w", err)
	}
	detail := map[string]any{}
	if err := json.Unmarshal([]byte(detailJSON), &detail); err != nil {
		detail = map[string]any{}
	}
	return TraceRow{
		TraceID:    traceID,
		DeliveryID: deliveryID.String,
		Seq:        seq,
		Kind:       kind,
		Stage:      stage,
		Status:     status,
		PeerID:     peerID.String,
		FromPeerID: fromPeerID.String,
		TS:         ts,
		Detail:     detail,
	}, nil
}

// placeholders returns "?,?,..." with n marks.
func placeholders(n int) string {
	return strings.Repeat(",?", n)[1:]
}

// nullString stores empty strings as SQL NULL.
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// ClosedAskThreadsSince returns the correlation ids of asks that involved peerID
// (as asker or recipient) and closed successfully after since, oldest first.
// This is the durable "which conversations happened" query behind git trailers:
// the in-memory AskTracker forgets closed asks on TTL, the trace ledger does not.
// A zero since means "any time still in the ledger".
func (s *Store) ClosedAskThreadsSince(ctx context.Context, peerID string, since time.Time) ([]string, error) {
	sinceTS := ""
	if !since.IsZero() {
		sinceTS = since.UTC().Format(tsLayout)
	}
	const q = `SELECT trace_id FROM delivery_traces
		WHERE kind = 'ask' AND stage = 'closed' AND status != 'fail'
		  AND (peer_id = ? OR from_peer_id = ?) AND ts > ?
		GROUP BY trace_id ORDER BY MIN(ts) ASC`
	rows, err := s.db.QueryContext(ctx, q, peerID, peerID, sinceTS)
	if err != nil {
		return nil, fmt.Errorf("closed ask threads for %s: %w", peerID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, fmt.Errorf("scan closed ask thread: %w", err)
		}
		out = append(out, cid)
	}
	return out, rows.Err()
}

// TracesWithStage returns every row recorded at stage after since, oldest
// first. Routing replay reads route_decision rows through this.
func (s *Store) TracesWithStage(ctx context.Context, stage string, since time.Time) ([]TraceRow, error) {
	sinceTS := ""
	if !since.IsZero() {
		sinceTS = since.UTC().Format(tsLayout)
	}
	const q = `SELECT trace_id, delivery_id, seq, kind, stage, status,
		       peer_id, from_peer_id, ts, detail_json
		FROM delivery_traces
		WHERE stage = ? AND ts > ?
		ORDER BY ts ASC, trace_id ASC`
	rows, err := s.db.QueryContext(ctx, q, stage, sinceTS)
	if err != nil {
		return nil, fmt.Errorf("load %s traces: %w", stage, err)
	}
	defer rows.Close()
	var out []TraceRow
	for rows.Next() {
		tr, err := scanTraceRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}

// TraceThread is one ask or notify trace and its latest activity.
type TraceThread struct {
	TraceID string
	Kind    string
	LastTS  string
}

// TraceThreadsSince lists ask and notify traces active since since, newest
// activity first (then trace id, descending). The wire view pages through it.
func (s *Store) TraceThreadsSince(ctx context.Context, since time.Time) ([]TraceThread, error) {
	const q = `SELECT trace_id, MIN(kind), MAX(ts) AS last FROM delivery_traces
		WHERE kind IN ('ask', 'notify') AND ts >= ?
		GROUP BY trace_id ORDER BY last DESC, trace_id DESC`
	rows, err := s.db.QueryContext(ctx, q, formatTS(since))
	if err != nil {
		return nil, fmt.Errorf("list trace threads: %w", err)
	}
	defer rows.Close()
	var out []TraceThread
	for rows.Next() {
		var t TraceThread
		if err := rows.Scan(&t.TraceID, &t.Kind, &t.LastTS); err != nil {
			return nil, fmt.Errorf("scan trace thread: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// AssistantTurnsBetween counts the assistant chat turns peerID posted in the
// window (from, to]: the work a recipient spent while an ask was open.
func (s *Store) AssistantTurnsBetween(ctx context.Context, peerID string, from, to time.Time) (int, error) {
	const q = `SELECT COUNT(*) FROM events
		WHERE type = 'chat_turn' AND peer_id = ? AND timestamp > ? AND timestamp <= ?
		  AND json_extract(payload_json, '$.role') = 'assistant'`
	var n int
	err := s.db.QueryRowContext(ctx, q, peerID, formatTS(from), formatTS(to)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count assistant turns for %s: %w", peerID, err)
	}
	return n, nil
}

// traceContentKeys hold authored text in a trace stage's detail: the ask,
// its reply, a delegation note, and the routing input's copy of the ask.
var traceContentKeys = []string{"$.text", "$.reply", "$.note", "$.request.text"}

// deliveryTraceRetention: a stage is a record; its text is content.
var deliveryTraceRetention = tableRetention{
	tables: []string{"delivery_traces"},
	rules: func(c retentionCutoffs) (records, content []sweepRule) {
		if c.records != "" {
			records = append(records, sweepRule{name: "delivery_traces.delete", table: "delivery_traces",
				// A received ask's doubt stays while its record can still be
				// created again, so a repeat answers it the same (#1435).
				where: "ts < ? AND NOT (stage = '" + StageDeliveryUncertain + "' AND trace_id IN (SELECT id FROM remote_inbound))", args: []any{c.records}})
		}
		if c.content != "" {
			content = append(content, sweepRule{name: "delivery_traces.strip", table: "delivery_traces",
				where: "ts < ? AND " + jsonPresent("detail_json", traceContentKeys),
				set:   jsonStrip("detail_json", traceContentKeys), args: []any{c.content}})
		}
		return records, content
	},
}
