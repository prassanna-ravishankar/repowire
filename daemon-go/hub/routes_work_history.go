package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/repowire/repowire/daemon-go/state"
)

type workRunsRequest struct {
	CalendarID string
	Limit      *int
	Cursor     string
}

// A run cursor is a typed position, not a snapshot. Updates to run status do
// not move its immutable time key; new inserts and retention can change pages.
type workRunCursor struct {
	Version    int    `json:"v"`
	CalendarID string `json:"calendar"`
	At         string `json:"at"`
	Basis      string `json:"basis"`
	ID         string `json:"id"`
}

const runTimeKeyLayout = "2006-01-02T15:04:05.000000000Z"

func encodeRunCursor(c workRunCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeRunCursor(raw, calendarID string) (workRunCursor, error) {
	bad := func() (workRunCursor, error) {
		return workRunCursor{}, routeErr(http.StatusBadRequest, "malformed or mismatched run cursor")
	}
	if len(raw) > 2048 {
		return bad()
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return bad()
	}
	var c workRunCursor
	if json.Unmarshal(b, &c) != nil || c.Version != 1 || c.CalendarID != calendarID || c.ID == "" || len(c.ID) > 256 {
		return bad()
	}
	if c.Basis != "scheduled" && c.Basis != "created" {
		return bad()
	}
	if c.At == "" {
		if c.Basis != "created" {
			return bad()
		}
	} else if parsed, err := time.Parse(runTimeKeyLayout, c.At); err != nil || parsed.UTC().Format(runTimeKeyLayout) != c.At {
		return bad()
	}
	return c, nil
}

func (h *Hub) handleWorkRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	result, err := h.jobRuns(r.Context(), workRunsRequest{CalendarID: r.PathValue("work_id"), Limit: queryLimit(q, 12), Cursor: q.Get("cursor")})
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Hub) jobRuns(ctx context.Context, req workRunsRequest) (map[string]any, error) {
	if err := h.workRouteReady(); err != nil {
		return nil, err
	}
	var after *state.WorkRunCursor
	if req.Cursor != "" {
		c, err := decodeRunCursor(req.Cursor, req.CalendarID)
		if err != nil {
			return nil, err
		}
		// Validate a retained boundary against immutable source/time metadata.
		// A boundary removed by retention is still a usable keyset position.
		boundary, err := h.work.store.GetWork(ctx, c.ID)
		if err != nil {
			return nil, routeErr(http.StatusInternalServerError, err.Error())
		}
		if boundary != nil {
			at, basis, _ := state.CalendarRunTime(boundary)
			if boundary.SourceKind == nil || *boundary.SourceKind != "calendar" || boundary.SourceID == nil || *boundary.SourceID != req.CalendarID || at != c.At || basis != c.Basis {
				return nil, routeErr(http.StatusBadRequest, "malformed or mismatched run cursor")
			}
		}
		after = &state.WorkRunCursor{At: c.At, WorkID: c.ID}
	}
	// Calendar entries are configuration and exempt from record retention.
	// Cancelled templates still have history; unknown/deleted templates don't
	// acquire an identity from orphaned records or a matching title.
	calendar, err := h.work.store.GetCalendarEntry(ctx, req.CalendarID)
	if err != nil {
		return nil, routeErr(http.StatusInternalServerError, err.Error())
	}
	if calendar == nil {
		return nil, routeErr(http.StatusNotFound, "No recurring job: "+req.CalendarID)
	}
	runs, next, err := h.work.store.ListCalendarRuns(ctx, req.CalendarID, pageLimit(req.Limit, 12, 100), after)
	if err != nil {
		return nil, routeErr(http.StatusInternalServerError, err.Error())
	}
	work := make([]map[string]any, 0, len(runs))
	now := time.Now()
	for _, run := range runs {
		row := summaryStatus(run.Work.Status())
		row["group"] = workRowGroup(run.Work.State, run.Work.UpdatedAt, now)
		row["scheduled_due_at"] = run.ScheduledDueAt
		row["timestamp_basis"] = run.TimestampBasis
		work = append(work, row)
	}
	body := map[string]any{"work": work, "next_cursor": nil}
	if next != nil {
		body["next_cursor"] = encodeRunCursor(workRunCursor{Version: 1, CalendarID: req.CalendarID, At: next.At, Basis: runs[len(runs)-1].TimestampBasis, ID: next.WorkID})
	}
	if raw, err := json.Marshal(body); err != nil {
		return nil, routeErr(http.StatusInternalServerError, err.Error())
	} else if len(raw) > jobListMaxBytes {
		return nil, routeErr(http.StatusRequestEntityTooLarge, "run history page too large; request a smaller limit")
	}
	return body, nil
}
