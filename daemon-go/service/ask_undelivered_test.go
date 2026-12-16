package service

import (
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/state"
)

func TestUndeliveredOutcomeReadsOnlyTheHoldersUndeliveredCopy(t *testing.T) {
	since := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return since.Add(d).Format("2006-01-02T15:04:05.000Z") }
	row := func(stage, peer string, d time.Duration, detail map[string]any) state.TraceRow {
		return state.TraceRow{Stage: stage, PeerID: peer, TS: at(d), Detail: detail}
	}
	deferred := row("websocket_sent", "b", 0, map[string]any{"transport": "deferred"})
	for name, tc := range map[string]struct {
		rows    []state.TraceRow
		outcome string
	}{
		"expired":                  {[]state.TraceRow{deferred, row("expired", "b", time.Second, nil)}, "expired"},
		"lost":                     {[]state.TraceRow{deferred, row("lost", "b", time.Second, nil)}, "lost"},
		"dropped by the cap":       {[]state.TraceRow{row("dropped", "b", time.Second, map[string]any{"reason": "queue_cap"})}, "dropped"},
		"dropped because it moved": {[]state.TraceRow{row("dropped", "b", time.Second, map[string]any{"reason": "reassigned"})}, ""},
		"another holder's copy":    {[]state.TraceRow{row("expired", "a", time.Second, nil)}, ""},
		"before it was assigned":   {[]state.TraceRow{row("expired", "b", -time.Second, nil)}, ""},
		"handed over, then expired": {[]state.TraceRow{
			row("thread_input_accepted", "b", 0, nil), row("expired", "b", time.Second, nil)}, ""},
		"dequeued, then a copy expired": {[]state.TraceRow{
			deferred, row("dequeued", "b", time.Second, nil), row("expired", "b", 2*time.Second, nil)}, ""},
		"sent live without a receipt": {[]state.TraceRow{
			row("websocket_sent", "b", 0, map[string]any{"transport": "ws"}), row("expired", "b", time.Second, nil)}, ""},
		"nothing left the queue": {[]state.TraceRow{deferred}, ""},
	} {
		got, ok := UndeliveredOutcome(tc.rows, "b", since)
		if got != tc.outcome || ok != (tc.outcome != "") {
			t.Errorf("%s: %q %v, want %q", name, got, ok, tc.outcome)
		}
	}
}

// A fan-out child that closed undelivered never reached its recipient: it
// counts as failed, not acked.
func TestAnUndeliveredFanOutChildFailed(t *testing.T) {
	if got := askManyChildStatus(&Ask{Closed: true, CloseReason: CloseUndelivered}); got != "failed" {
		t.Fatalf("status = %q", got)
	}
}
