package state

// work.go ports repowire/daemon/state/work.py (SQLiteWorkStore) onto the existing
// state.Store. It reads/writes the schema-v12 `tracked_work` table verbatim; it
// never creates or migrates it. Method semantics match the Python store exactly.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ErrAttemptIDRequired and ErrStaleAttempt mirror the ValueError/RuntimeError that
// update_state() raises when a runner-managed terminal transition is mis-sequenced.
// ErrCancelRequested refuses requeueing cancel-requested work: AcquireForDispatch
// never acquires it, so it would sit queued forever.
var (
	ErrAttemptIDRequired = errors.New("attempt_id is required for runner-managed job updates")
	ErrStaleAttempt      = errors.New("stale_attempt")
	ErrCancelRequested   = errors.New("cancel_requested work cannot be queued")
)

// WorkState is one of the eleven tracked-work lifecycle states (work_store.py).
type WorkState = string

// workStates mirrors WORK_STATES in work_store.py.
var workStates = map[string]struct{}{
	"queued":         {},
	"dispatching":    {},
	"deferred":       {},
	"delivered":      {},
	"running":        {},
	"awaiting_input": {},
	"completed":      {},
	"failed":         {},
	"cancelled":      {},
	"blocked":        {},
	"expired":        {},
	"unavailable":    {},
}

// terminalWorkStates mirrors TERMINAL_WORK_STATES in work_store.py.
var terminalWorkStates = map[string]struct{}{
	"completed":   {},
	"failed":      {},
	"cancelled":   {},
	"expired":     {},
	"unavailable": {},
}

// OpenWorkStates returns the states that are not terminal, sorted.
func OpenWorkStates() []string {
	out := make([]string, 0, len(workStates))
	for k := range workStates {
		if !IsTerminalState(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// IsTerminalState reports whether state is a terminal work state.
func IsTerminalState(state string) bool {
	_, ok := terminalWorkStates[state]
	return ok
}

// validateWorkState returns the state if valid, else an error (work_store.validate_state).
func validateWorkState(state string) (string, error) {
	if _, ok := workStates[state]; !ok {
		keys := make([]string, 0, len(workStates))
		for k := range workStates {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return "", fmt.Errorf("state must be one of %v; got %q", keys, state)
	}
	return state, nil
}

// TrackedWork is the daemon-owned lifecycle record (work_store.TrackedWork).
// JSON-blob columns are decoded into generic containers to preserve the Python
// store's untyped semantics.
type TrackedWork struct {
	WorkID                  string
	State                   string
	CreatedAt               string
	UpdatedAt               string
	Title                   string
	Kind                    string
	StateReason             *string
	Phase                   *string
	Progress                map[string]any
	ProgressEvents          []any
	OwnerPeerID             *string
	AssignedPeerID          *string
	RepowireSessionID       *string
	CorrelationID           *string
	Circle                  *string
	CreatedByPeerID         *string
	SourceKind              *string
	SourceID                *string
	Scope                   *string
	Visibility              string
	Request                 map[string]any
	DeadlineAt              *string
	ExpiresAt               *string
	ResultSummary           *string
	ResultData              map[string]any
	Error                   map[string]any
	Artifacts               []any
	Provenance              map[string]any
	CancelRequested         bool
	CancelRequestedAt       *string
	CancelRequestedByPeerID *string
	CancellationReason      *string
	CompletedAt             *string
}

// Terminal mirrors TrackedWork.terminal.
func (w *TrackedWork) Terminal() bool { return IsTerminalState(w.State) }

// WorkCreate carries the optional fields for CreateWork (mirrors create()'s kwargs).
type WorkCreate struct {
	Title             string
	Kind              string // defaults to "general" when empty
	CreatedByPeerID   *string
	OwnerPeerID       *string
	AssignedPeerID    *string
	RepowireSessionID *string
	CorrelationID     *string
	Circle            *string
	SourceKind        *string
	SourceID          *string
	Scope             *string
	Visibility        string // defaults to "circle" when empty
	Request           map[string]any
	DeadlineAt        *string
	ExpiresAt         *string
	Provenance        map[string]any
}

// WorkFilter narrows ListWork (mirrors list_all()'s kwargs). nil fields are unset.
type WorkFilter struct {
	State  *string
	States []string // any of these (a list view's group); with State, both apply
	// Windows, when set, is a group as any of these: states, each optionally
	// limited to rows updated since or before a time. With States, both apply.
	Windows           []StateWindow
	OwnerPeerID       *string
	CreatedByPeerID   *string
	RepowireSessionID *string
	Circle            *string
	CorrelationID     *string
}

// StateWindow is some work states, optionally only rows updated at or after
// Since, or before Before (a list view's age split: attention keeps recent
// failures, closed takes older ones).
type StateWindow struct {
	States        []string
	Since, Before *time.Time
}

// windowTS is a time as the leading 19 characters every stored timestamp
// shares (the Go and Python writers differ only after the seconds), so a
// string comparison on them orders correctly.
func windowTS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05") }

// --- JSON column helpers, matching work_store.json_dumps/json_loads semantics. ---

// dumpJSONObject serializes a map with sorted keys and compact separators.
func dumpJSONObject(m map[string]any) string {
	if m == nil {
		return "{}"
	}
	b, err := marshalJSON(m)
	if err != nil {
		return "{}"
	}
	return b
}

// dumpJSONArray serializes a slice compactly.
func dumpJSONArray(a []any) string {
	if a == nil {
		return "[]"
	}
	b, err := marshalJSON(a)
	if err != nil {
		return "[]"
	}
	return b
}

// loadJSONObject decodes a column into a map, defaulting to empty on null/blank/non-object.
func loadJSONObject(raw sql.NullString) map[string]any {
	if !raw.Valid || raw.String == "" {
		return map[string]any{}
	}
	return decodeJSONObject(raw.String)
}

// loadJSONArray decodes a column into a slice, defaulting to empty on null/blank/non-array.
func loadJSONArray(raw sql.NullString) []any {
	if !raw.Valid || raw.String == "" {
		return []any{}
	}
	var v any
	if err := json.Unmarshal([]byte(raw.String), &v); err != nil {
		return []any{}
	}
	if a, ok := v.([]any); ok {
		return a
	}
	return []any{}
}

const workColumns = `work_id, title, kind, state, state_reason, phase, progress_json,
	progress_events_json, owner_peer_id, assigned_peer_id, repowire_session_id,
	correlation_id, circle, created_by_peer_id, source_kind, source_id, scope,
	visibility, request_json, deadline_at, expires_at, result_summary,
	result_data_json, error_json, artifacts_json, provenance_json, cancel_requested,
	cancel_requested_at, cancel_requested_by_peer_id, cancellation_reason,
	completed_at, created_at, updated_at`

// scanWork reads one tracked_work row in workColumns order.
func scanWork(row interface{ Scan(...any) error }) (*TrackedWork, error) {
	var (
		workID, state, visibility, title, kind           string
		createdAt, updatedAt                             string
		stateReason, phase                               sql.NullString
		progressJSON, progressEventsJSON                 sql.NullString
		ownerPeerID, assignedPeerID, repowireSessionID   sql.NullString
		correlationID, circle, createdByPeerID           sql.NullString
		sourceKind, sourceID, scope                      sql.NullString
		requestJSON, deadlineAt, expiresAt, resultSummry sql.NullString
		resultDataJSON, errorJSON, artifactsJSON         sql.NullString
		provenanceJSON                                   sql.NullString
		cancelRequested                                  int64
		cancelRequestedAt, cancelRequestedBy             sql.NullString
		cancellationReason, completedAt                  sql.NullString
	)
	if err := row.Scan(
		&workID, &title, &kind, &state, &stateReason, &phase, &progressJSON,
		&progressEventsJSON, &ownerPeerID, &assignedPeerID, &repowireSessionID,
		&correlationID, &circle, &createdByPeerID, &sourceKind, &sourceID, &scope,
		&visibility, &requestJSON, &deadlineAt, &expiresAt, &resultSummry,
		&resultDataJSON, &errorJSON, &artifactsJSON, &provenanceJSON, &cancelRequested,
		&cancelRequestedAt, &cancelRequestedBy, &cancellationReason,
		&completedAt, &createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	validated, err := validateWorkState(state)
	if err != nil {
		return nil, err
	}
	return &TrackedWork{
		WorkID:                  workID,
		Title:                   title,
		Kind:                    kind,
		State:                   validated,
		StateReason:             nullStringPtr(stateReason),
		Phase:                   nullStringPtr(phase),
		Progress:                loadJSONObject(progressJSON),
		ProgressEvents:          loadJSONArray(progressEventsJSON),
		OwnerPeerID:             nullStringPtr(ownerPeerID),
		AssignedPeerID:          nullStringPtr(assignedPeerID),
		RepowireSessionID:       nullStringPtr(repowireSessionID),
		CorrelationID:           nullStringPtr(correlationID),
		Circle:                  nullStringPtr(circle),
		CreatedByPeerID:         nullStringPtr(createdByPeerID),
		SourceKind:              nullStringPtr(sourceKind),
		SourceID:                nullStringPtr(sourceID),
		Scope:                   nullStringPtr(scope),
		Visibility:              visibility,
		Request:                 loadJSONObject(requestJSON),
		DeadlineAt:              nullStringPtr(deadlineAt),
		ExpiresAt:               nullStringPtr(expiresAt),
		ResultSummary:           nullStringPtr(resultSummry),
		ResultData:              loadJSONObject(resultDataJSON),
		Error:                   loadJSONObject(errorJSON),
		Artifacts:               loadJSONArray(artifactsJSON),
		Provenance:              loadJSONObject(provenanceJSON),
		CancelRequested:         cancelRequested != 0,
		CancelRequestedAt:       nullStringPtr(cancelRequestedAt),
		CancelRequestedByPeerID: nullStringPtr(cancelRequestedBy),
		CancellationReason:      nullStringPtr(cancellationReason),
		CompletedAt:             nullStringPtr(completedAt),
		CreatedAt:               createdAt,
		UpdatedAt:               updatedAt,
	}, nil
}

func prepareWork(in WorkCreate) *TrackedWork {
	now := nowISO()
	kind := in.Kind
	if kind == "" {
		kind = "general"
	}
	visibility := in.Visibility
	if visibility == "" {
		visibility = "circle"
	}
	return &TrackedWork{
		WorkID:            newID("work-"),
		Title:             in.Title,
		Kind:              kind,
		State:             "queued",
		Progress:          orEmptyMap(nil),
		ProgressEvents:    []any{},
		OwnerPeerID:       in.OwnerPeerID,
		AssignedPeerID:    in.AssignedPeerID,
		RepowireSessionID: in.RepowireSessionID,
		CorrelationID:     in.CorrelationID,
		Circle:            in.Circle,
		CreatedByPeerID:   in.CreatedByPeerID,
		SourceKind:        in.SourceKind,
		SourceID:          in.SourceID,
		Scope:             in.Scope,
		Visibility:        visibility,
		Request:           orEmptyMap(in.Request),
		DeadlineAt:        in.DeadlineAt,
		ExpiresAt:         in.ExpiresAt,
		ResultData:        map[string]any{},
		Error:             map[string]any{},
		Artifacts:         []any{},
		Provenance:        orEmptyMap(in.Provenance),
		CreatedAt:         now,
		UpdatedAt:         now,
	}
}

type workExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertWork(ctx context.Context, db workExecer, w *TrackedWork) error {
	const q = `INSERT INTO tracked_work(` + workColumns + `, history_at) VALUES (
		?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
		?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	historyAt, _, _ := CalendarRunTime(w)
	_, err := db.ExecContext(ctx, q,
		w.WorkID, w.Title, w.Kind, w.State, strOrNil(w.StateReason), strOrNil(w.Phase),
		dumpJSONObject(w.Progress), dumpJSONArray(w.ProgressEvents),
		strOrNil(w.OwnerPeerID), strOrNil(w.AssignedPeerID), strOrNil(w.RepowireSessionID),
		strOrNil(w.CorrelationID), strOrNil(w.Circle), strOrNil(w.CreatedByPeerID),
		strOrNil(w.SourceKind), strOrNil(w.SourceID), strOrNil(w.Scope),
		w.Visibility, dumpJSONObject(w.Request), strOrNil(w.DeadlineAt), strOrNil(w.ExpiresAt),
		strOrNil(w.ResultSummary), dumpJSONObject(w.ResultData), dumpJSONObject(w.Error),
		dumpJSONArray(w.Artifacts), dumpJSONObject(w.Provenance), boolToInt(w.CancelRequested),
		strOrNil(w.CancelRequestedAt), strOrNil(w.CancelRequestedByPeerID),
		strOrNil(w.CancellationReason), strOrNil(w.CompletedAt), w.CreatedAt, w.UpdatedAt, historyAt,
	)
	if err != nil {
		return fmt.Errorf("create work %s: %w", w.WorkID, err)
	}
	return nil
}

// CreateWork inserts a new tracked_work row in the "queued" state and returns it.
func (s *Store) CreateWork(ctx context.Context, in WorkCreate) (*TrackedWork, error) {
	w := prepareWork(in)
	if err := insertWork(ctx, s.db, w); err != nil {
		return nil, err
	}
	return w, nil
}

// GetWork fetches one tracked_work row, returning (nil, nil) if absent.
func (s *Store) GetWork(ctx context.Context, workID string) (*TrackedWork, error) {
	const q = `SELECT ` + workColumns + ` FROM tracked_work WHERE work_id = ?`
	w, err := scanWork(s.db.QueryRowContext(ctx, q, workID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan work %s: %w", workID, err)
	}
	return w, nil
}

// workWhere builds the WHERE clause shared by ListWork and ListWorkPage.
func workWhere(f WorkFilter) ([]string, []any, error) {
	var clauses []string
	var params []any
	if f.State != nil {
		if _, err := validateWorkState(*f.State); err != nil {
			return nil, nil, err
		}
		clauses = append(clauses, "state = ?")
		params = append(params, *f.State)
	}
	if f.States != nil {
		for _, st := range f.States {
			if _, err := validateWorkState(st); err != nil {
				return nil, nil, err
			}
			params = append(params, st)
		}
		if len(f.States) == 0 {
			clauses = append(clauses, "0")
		} else {
			clauses = append(clauses, "state IN ("+placeholders(len(f.States))+")")
		}
	}
	if f.Windows != nil {
		var ors []string
		for _, w := range f.Windows {
			if len(w.States) == 0 {
				continue
			}
			for _, st := range w.States {
				if _, err := validateWorkState(st); err != nil {
					return nil, nil, err
				}
				params = append(params, st)
			}
			c := "state IN (" + placeholders(len(w.States)) + ")"
			if w.Since != nil {
				c += " AND substr(updated_at, 1, 19) >= ?"
				params = append(params, windowTS(*w.Since))
			}
			if w.Before != nil {
				c += " AND substr(updated_at, 1, 19) < ?"
				params = append(params, windowTS(*w.Before))
			}
			ors = append(ors, "("+c+")")
		}
		if len(ors) == 0 {
			clauses = append(clauses, "0")
		} else {
			clauses = append(clauses, "("+strings.Join(ors, " OR ")+")")
		}
	}
	for _, c := range []struct {
		col string
		v   *string
	}{
		{"owner_peer_id", f.OwnerPeerID},
		{"created_by_peer_id", f.CreatedByPeerID},
		{"repowire_session_id", f.RepowireSessionID},
		{"correlation_id", f.CorrelationID},
		{"circle", f.Circle},
	} {
		if c.v != nil {
			clauses = append(clauses, c.col+" = ?")
			params = append(params, *c.v)
		}
	}
	return clauses, params, nil
}

func (s *Store) queryWork(ctx context.Context, q string, params []any) ([]*TrackedWork, error) {
	rows, err := s.db.QueryContext(ctx, q, params...)
	if err != nil {
		return nil, fmt.Errorf("list work: %w", err)
	}
	defer rows.Close()
	var out []*TrackedWork
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			return nil, fmt.Errorf("scan work row: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func whereSQL(clauses []string) string {
	if len(clauses) == 0 {
		return ""
	}
	return "WHERE " + strings.Join(clauses, " AND ")
}

// ListWork returns matching rows ordered by updated_at DESC (list_all()).
func (s *Store) ListWork(ctx context.Context, f WorkFilter) ([]*TrackedWork, error) {
	clauses, params, err := workWhere(f)
	if err != nil {
		return nil, err
	}
	return s.queryWork(ctx, `SELECT `+workColumns+` FROM tracked_work `+whereSQL(clauses)+` ORDER BY updated_at DESC`, params)
}

// PageCursor is a keyset position in a newest-first list: the sort
// timestamp, compared as stored, and the row id that breaks ties. The next
// page holds the rows strictly before it.
type PageCursor struct {
	At string
	ID string
}

// WorkCursor is the position after which ListWorkPage continues: the last
// row of the previous page. updated_at is compared as stored (every writer
// uses nowISO's fixed format); work_id breaks ties.
type WorkCursor struct {
	UpdatedAt string
	WorkID    string
}

// ListWorkPage returns up to limit matching rows, newest first, after the
// cursor (nil for the first page), and the cursor for the next page (nil on
// the last one). It reads limit+1 rows to know whether there is a next page.
// List views page; internal callers keep ListWork.
func (s *Store) ListWorkPage(ctx context.Context, f WorkFilter, limit int, after *WorkCursor) ([]*TrackedWork, *WorkCursor, error) {
	if limit < 1 {
		return nil, nil, fmt.Errorf("limit must be at least 1; got %d", limit)
	}
	clauses, params, err := workWhere(f)
	if err != nil {
		return nil, nil, err
	}
	if after != nil {
		clauses = append(clauses, "(updated_at, work_id) < (?, ?)")
		params = append(params, after.UpdatedAt, after.WorkID)
	}
	rows, err := s.queryWork(ctx, `SELECT `+workColumns+` FROM tracked_work `+whereSQL(clauses)+
		` ORDER BY updated_at DESC, work_id DESC LIMIT ?`, append(params, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if len(rows) <= limit {
		return rows, nil, nil
	}
	rows = rows[:limit]
	last := rows[limit-1]
	return rows, &WorkCursor{UpdatedAt: last.UpdatedAt, WorkID: last.WorkID}, nil
}

// WorkUpdate carries the optional fields for UpdateWorkState (update_state()'s kwargs).
// nil pointer/slice/map fields are left unchanged, matching the Python "is not None" guards.
type WorkUpdate struct {
	State         string
	StateReason   *string
	Phase         *string
	Progress      map[string]any
	ProgressNote  *string
	ResultSummary *string
	ResultData    map[string]any
	Error         map[string]any
	Artifacts     []any
	Provenance    map[string]any
	AttemptID     *string
}

// UpdateWorkState applies a state transition (update_state()). It enforces the
// runner-managed attempt guard and the terminal-immutability rule, returning a
// typed error on violation. Returns (nil, nil) when the work_id is unknown.
func (s *Store) UpdateWorkState(ctx context.Context, workID string, u WorkUpdate) (*TrackedWork, error) {
	return moving(func() (*TrackedWork, error) { return s.updateWorkStateOnce(ctx, workID, u) })
}

func (s *Store) updateWorkStateOnce(ctx context.Context, workID string, u WorkUpdate) (*TrackedWork, error) {
	if _, err := validateWorkState(u.State); err != nil {
		return nil, err
	}
	existing, err := s.GetWork(ctx, workID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, nil
	}

	currentAttempt := runnerCurrentAttempt(existing)
	if currentAttempt != "" && (u.State == "completed" || u.State == "failed" || u.State == "cancelled") {
		if u.AttemptID == nil || *u.AttemptID == "" {
			return nil, ErrAttemptIDRequired
		}
		if *u.AttemptID != currentAttempt {
			return nil, ErrStaleAttempt
		}
	}
	if existing.Terminal() && u.State != existing.State {
		return nil, fmt.Errorf("terminal work %s is already %s; terminal state cannot be changed", workID, existing.State)
	}
	if existing.CancelRequested && u.State == "queued" {
		return nil, ErrCancelRequested
	}

	completedAt := existing.CompletedAt
	if IsTerminalState(u.State) && completedAt == nil {
		v := nowISO()
		completedAt = &v
	}

	progressEvents := append([]any{}, existing.ProgressEvents...)
	if u.ProgressNote != nil && *u.ProgressNote != "" {
		phase := strOrNil(existing.Phase)
		if u.Phase != nil {
			phase = *u.Phase
		}
		progressEvents = append(progressEvents, map[string]any{
			"at":    nowISO(),
			"note":  *u.ProgressNote,
			"state": u.State,
			"phase": phase,
		})
	}

	progress := existing.Progress
	if u.Progress != nil {
		progress = u.Progress
	}
	resultSummary := existing.ResultSummary
	if u.ResultSummary != nil {
		resultSummary = u.ResultSummary
	}
	resultData := existing.ResultData
	if u.ResultData != nil {
		resultData = u.ResultData
	}
	errObj := existing.Error
	if u.Error != nil {
		errObj = u.Error
	}
	artifacts := existing.Artifacts
	if u.Artifacts != nil {
		artifacts = u.Artifacts
	}
	provenance := existing.Provenance
	if u.Provenance != nil {
		provenance = u.Provenance
	}

	const q = `UPDATE tracked_work SET
		state = ?, state_reason = ?, phase = ?, progress_json = ?,
		progress_events_json = ?, result_summary = ?, result_data_json = ?,
		error_json = ?, artifacts_json = ?, provenance_json = ?,
		completed_at = ?, updated_at = ?
		WHERE work_id = ?`
	err = s.casExec(ctx, q, existing,
		u.State, strOrNil(u.StateReason), strOrNil(u.Phase), dumpJSONObject(progress),
		dumpJSONArray(progressEvents), strOrNil(resultSummary), dumpJSONObject(resultData),
		dumpJSONObject(errObj), dumpJSONArray(artifacts), dumpJSONObject(provenance),
		strOrNil(completedAt), nowISO(), workID,
	)
	if err != nil {
		return nil, wrapWorkErr(err, "update work %s", workID)
	}
	return s.GetWork(ctx, workID)
}

// CancelWork requests cancellation (cancel()). queued work, and blocked work that
// was never dispatched, transition straight to cancelled: no executor holds
// either, so nothing would observe a cooperative cancel (#458). Other
// non-terminal work is flagged for cooperative cancel; terminal work records the
// request without changing state.
func (s *Store) CancelWork(ctx context.Context, workID string, requestedByPeerID *string, reason string) (*TrackedWork, error) {
	return moving(func() (*TrackedWork, error) { return s.cancelWorkOnce(ctx, workID, requestedByPeerID, reason) })
}

func (s *Store) cancelWorkOnce(ctx context.Context, workID string, requestedByPeerID *string, reason string) (*TrackedWork, error) {
	if reason == "" {
		reason = "cancel_requested"
	}
	existing, err := s.GetWork(ctx, workID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, nil
	}
	requestedAt := nowISO()

	if existing.Terminal() {
		const q = `UPDATE tracked_work SET
			cancel_requested = 1,
			cancel_requested_at = COALESCE(cancel_requested_at, ?),
			cancel_requested_by_peer_id = COALESCE(cancel_requested_by_peer_id, ?),
			cancellation_reason = COALESCE(cancellation_reason, ?),
			updated_at = ?
			WHERE work_id = ?`
		if err := s.casExec(ctx, q, existing, requestedAt, strOrNil(requestedByPeerID), reason, requestedAt, workID); err != nil {
			return nil, wrapWorkErr(err, "cancel terminal work %s", workID)
		}
		return s.GetWork(ctx, workID)
	}

	if existing.State == "queued" || (existing.State == "blocked" && runnerCurrentAttempt(existing) == "") {
		const q = `UPDATE tracked_work SET
			state = 'cancelled', state_reason = ?, cancel_requested = 1,
			cancel_requested_at = ?, cancel_requested_by_peer_id = ?,
			cancellation_reason = ?, completed_at = ?, updated_at = ?
			WHERE work_id = ?`
		if err := s.casExec(ctx, q, existing, reason, requestedAt, strOrNil(requestedByPeerID), reason, requestedAt, requestedAt, workID); err != nil {
			return nil, wrapWorkErr(err, "cancel queued or blocked work %s", workID)
		}
		return s.GetWork(ctx, workID)
	}

	const q = `UPDATE tracked_work SET
		state_reason = ?, cancel_requested = 1, cancel_requested_at = ?,
		cancel_requested_by_peer_id = ?, cancellation_reason = ?, updated_at = ?
		WHERE work_id = ?`
	if err := s.casExec(ctx, q, existing, reason, requestedAt, strOrNil(requestedByPeerID), reason, requestedAt, workID); err != nil {
		return nil, wrapWorkErr(err, "cancel in-flight work %s", workID)
	}
	return s.GetWork(ctx, workID)
}

// ErrWorkMoved says the work is no longer in the state, or on the attempt,
// its caller acted on: something else changed it first (#1523).
var ErrWorkMoved = errors.New("the job moved on since it was read")

// errWorkChanged says a conditional write found the work changed since its
// read: moving reads it again.
var errWorkChanged = errors.New("work changed under the write")

// beforeConditionalWrite runs between a writer's read and its write: a test
// lands a concurrent change there.
var beforeConditionalWrite = func(workID string) {}

// casTries bounds how often a writer reads work again that keeps changing
// under it.
const casTries = 8

// casExec runs a tracked_work UPDATE ending in "WHERE work_id = ?" only if
// the row still has the state and current attempt of read, the work its
// writer decided on. Otherwise it changes nothing and answers
// errWorkChanged.
func (s *Store) casExec(ctx context.Context, q string, read *TrackedWork, args ...any) error {
	beforeConditionalWrite(read.WorkID)
	// A current_attempt_id that is not a string reads as none, as
	// runnerCurrentAttempt reads it.
	q += ` AND state = ? AND (CASE WHEN json_type(provenance_json, '$.runner.current_attempt_id') = 'text' THEN json_extract(provenance_json, '$.runner.current_attempt_id') ELSE '' END) = ?`
	res, err := s.db.ExecContext(ctx, q, append(args, read.State, runnerCurrentAttempt(read))...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(errWorkChanged, err)
	}
	return nil
}

// moving runs a writer (read, check, conditional write) again while its
// write finds the work changed, so every check is made against what the
// write replaces. Work that keeps changing answers ErrWorkMoved.
func moving(write func() (*TrackedWork, error)) (*TrackedWork, error) {
	for range casTries {
		work, err := write()
		if !errors.Is(err, errWorkChanged) {
			return work, err
		}
	}
	return nil, ErrWorkMoved
}

// movedIf is ErrWorkMoved for a caller that checked the work first, and
// nothing for one that did not.
func movedIf(checked bool) error {
	if checked {
		return ErrWorkMoved
	}
	return nil
}

// wrapWorkErr names a failed write, leaving errWorkChanged for moving.
func wrapWorkErr(err error, format string, workID string) error {
	if errors.Is(err, errWorkChanged) {
		return err
	}
	return fmt.Errorf(format+": %w", workID, err)
}

// AcquireOptions tunes AcquireForDispatch (acquire_for_dispatch()'s kwargs).
type AcquireOptions struct {
	RunnerOwnerID string
	LeaseUntil    string
	AttemptID     string // generated when empty
	IgnoreDueAt   bool
	Retry         bool
	// FromAttempt, when set, makes the acquire conditional on the work's
	// current attempt still being this one; otherwise ErrWorkMoved.
	FromAttempt *string
}

// AcquireForDispatch claims work for a runner, recording a fresh attempt and
// transitioning to "dispatching" (acquire_for_dispatch()). It is the retry path:
// with Retry=true it admits failed/unavailable/delivered work; otherwise
// queued/failed/unavailable. Returns (nil, nil) when the work is absent,
// cancel-requested, in a disallowed state, or not yet due.
func (s *Store) AcquireForDispatch(ctx context.Context, workID string, opt AcquireOptions) (*TrackedWork, error) {
	if opt.AttemptID == "" {
		opt.AttemptID = newID("attempt-")
	}
	return moving(func() (*TrackedWork, error) { return s.acquireOnce(ctx, workID, opt) })
}

func (s *Store) acquireOnce(ctx context.Context, workID string, opt AcquireOptions) (*TrackedWork, error) {
	now := nowISO()
	attemptID := opt.AttemptID
	if attemptID == "" {
		attemptID = newID("attempt-")
	}

	existing, err := s.GetWork(ctx, workID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, nil
	}
	// A retry is of the attempt its caller checked: if another retry, a
	// cancel or the deadline moved the work on from it, the caller hears so
	// rather than a run that dispatched nothing (#1523).
	checked := opt.FromAttempt != nil
	if checked && runnerCurrentAttempt(existing) != *opt.FromAttempt {
		return nil, ErrWorkMoved
	}
	if existing.CancelRequested {
		return nil, movedIf(checked)
	}
	allowed := map[string]struct{}{"queued": {}, "failed": {}, "unavailable": {}}
	if opt.Retry {
		// deferred: the retry route allows it only once the prompt's queued
		// copy is gone (#1447).
		allowed = map[string]struct{}{"failed": {}, "unavailable": {}, "delivered": {}, "deferred": {}}
	}
	if _, ok := allowed[existing.State]; !ok {
		return nil, movedIf(checked)
	}
	if dueAt := requestDueAt(existing); dueAt != "" && !opt.IgnoreDueAt {
		due, perr := workParseISO(dueAt)
		if perr == nil && due.After(time.Now().UTC()) {
			return nil, nil
		}
	}

	provenance := runnerProvenance(existing)
	runner := provenance["runner"].(map[string]any)
	attempts := toAnySlice(runner["attempts"])
	attempts = append(attempts, map[string]any{
		"attempt_id":         attemptID,
		"status":             "dispatching",
		"phase":              "acquired",
		"started_at":         now,
		"completed_at":       nil,
		"runner_owner_id":    opt.RunnerOwnerID,
		"lease_until":        opt.LeaseUntil,
		"assigned_peer_id":   strOrNil(existing.AssignedPeerID),
		"assigned_peer_info": map[string]any{},
		"tmux":               map[string]any{},
		"correlation_id":     nil,
		"delivery_state":     nil,
		"error":              map[string]any{},
	})
	runner["attempt_count"] = len(attempts)
	runner["current_attempt_id"] = attemptID
	runner["runner_owner_id"] = opt.RunnerOwnerID
	runner["acquired_at"] = now
	runner["lease_until"] = opt.LeaseUntil
	runner["attempts"] = attempts
	provenance["runner"] = runner

	const q = `UPDATE tracked_work SET
		state = ?, state_reason = ?, phase = ?, assigned_peer_id = ?,
		correlation_id = ?, provenance_json = ?, error_json = ?,
		completed_at = ?, updated_at = ?
		WHERE work_id = ?`
	err = s.casExec(ctx, q, existing,
		"dispatching", "dispatching", "acquired", strOrNil(existing.AssignedPeerID),
		strOrNil(existing.CorrelationID), dumpJSONObject(provenance), "{}",
		nil, nowISO(), workID,
	)
	if err != nil {
		return nil, wrapWorkErr(err, "acquire work %s", workID)
	}
	return s.GetWork(ctx, workID)
}

// --- runner-provenance helpers, matching work.py module functions. ---

// runnerProvenance returns a copy of provenance with a normalized runner block
// (_runner_provenance in work.py).
func runnerProvenance(w *TrackedWork) map[string]any {
	provenance := map[string]any{}
	for k, v := range w.Provenance {
		provenance[k] = v
	}
	runner := map[string]any{}
	if r, ok := provenance["runner"].(map[string]any); ok {
		for k, v := range r {
			runner[k] = v
		}
	}
	attempts := toAnySlice(runner["attempts"])
	if _, ok := runner["attempt_count"]; !ok {
		runner["attempt_count"] = len(attempts)
	}
	if _, ok := runner["attempts"]; !ok {
		runner["attempts"] = []any{}
	}
	provenance["runner"] = runner
	return provenance
}

// runnerCurrentAttempt returns the non-empty current_attempt_id, else ""
// (_runner_current_attempt in work.py).
func runnerCurrentAttempt(w *TrackedWork) string {
	runner, ok := w.Provenance["runner"].(map[string]any)
	if !ok {
		return ""
	}
	if cur, ok := runner["current_attempt_id"].(string); ok {
		return cur
	}
	return ""
}

// requestDueAt extracts request.execution.schedule.due_at, or "".
func requestDueAt(w *TrackedWork) string {
	exec, ok := w.Request["execution"].(map[string]any)
	if !ok {
		return ""
	}
	sched, ok := exec["schedule"].(map[string]any)
	if !ok {
		return ""
	}
	if due, ok := sched["due_at"].(string); ok {
		return due
	}
	return ""
}

// parseISO parses the ISO timestamps work.py writes (_parse_iso), normalizing to UTC.
// WorkDeadline is a non-terminal job's deadline_at.
type WorkDeadline struct {
	WorkID string
	State  string
	At     time.Time
}

// WorkDeadlines lists the deadline of every non-terminal job that has one.
// A deadline_at that does not parse as an ISO timestamp is skipped.
func (s *Store) WorkDeadlines(ctx context.Context) ([]WorkDeadline, error) {
	terminal := make([]string, 0, len(terminalWorkStates))
	params := make([]any, 0, len(terminalWorkStates))
	for state := range terminalWorkStates {
		terminal = append(terminal, "?")
		params = append(params, state)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT work_id, state, deadline_at FROM tracked_work
		WHERE deadline_at IS NOT NULL AND deadline_at <> '' AND state NOT IN (`+strings.Join(terminal, ",")+`)`, params...)
	if err != nil {
		return nil, fmt.Errorf("work deadlines: %w", err)
	}
	defer rows.Close()
	var out []WorkDeadline
	for rows.Next() {
		var d WorkDeadline
		var raw string
		if err := rows.Scan(&d.WorkID, &d.State, &raw); err != nil {
			return nil, err
		}
		if at, err := workParseISO(raw); err == nil {
			d.At = at
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

func workParseISO(value string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("unparseable ISO timestamp %q", value)
}

func toAnySlice(v any) []any {
	if a, ok := v.([]any); ok {
		return append([]any{}, a...)
	}
	return []any{}
}

func orEmptyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// workRetention: a terminal job is a record and keeps its request and
// result (the work product) until it goes; a live job is never touched.
var workRetention = tableRetention{
	tables: []string{"tracked_work"},
	rules: func(c retentionCutoffs) (records, content []sweepRule) {
		if c.records != "" {
			terminal := make([]string, 0, len(terminalWorkStates))
			for state := range terminalWorkStates {
				terminal = append(terminal, state)
			}
			sort.Strings(terminal)
			records = append(records, sweepRule{name: "tracked_work.delete", table: "tracked_work",
				where: "state IN " + inList(terminal) + " AND COALESCE(completed_at, updated_at) < ?", args: []any{c.records}})
		}
		return records, nil
	},
}
