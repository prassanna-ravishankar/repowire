package state

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

// TracesAbout's per-stage parts merge into one newest-first page of at most
// limit rows, and its cursor pages through the shown stages without a repeat
// or a gap (#1443).
func TestTracesAboutPagesTheShownStages(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stages := []string{"delivered", "send_failed", "nudged", "dropped", "routed"}
	for i := 0; i < 40; i++ {
		stage, status := stages[i%len(stages)], "ok"
		if stage == "dropped" && i%2 == 1 {
			status = "fail"
		}
		trace := fmt.Sprint("t", i)
		if err := s.RecordTrace(ctx, trace, "notify", stage, status, "", "repow-a", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	// The oracle: every stage in one query, filtered here, in its order.
	every, err := s.TracesAbout(ctx, "repow-a", TraceStages{}, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, r := range every {
		if r.Stage == "send_failed" || r.Stage == "nudged" || r.Stage == "dropped" && r.Status == "fail" {
			want = append(want, r.TraceID)
		}
	}
	if len(want) != 20 {
		t.Fatalf("setup: %d shown rows", len(want))
	}
	shown := TraceStages{Shown: []string{"send_failed", "nudged"}, OnFail: []string{"dropped"}}
	var got []string
	var cursor *PageCursor
	for page := 0; page < 20; page++ {
		rows, err := s.TracesAbout(ctx, "repow-a", shown, cursor, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 3 {
			t.Fatalf("page %d holds %d rows, limit 3", page, len(rows))
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			got = append(got, r.TraceID)
		}
		last := rows[len(rows)-1]
		cursor = &PageCursor{At: last.TS, ID: "tr-" + last.ID}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("paged %v\nwant  %v", got, want)
	}
}
