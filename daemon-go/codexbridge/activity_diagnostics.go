package codexbridge

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
)

// Diagnostic output is deliberately a closed vocabulary. No native identifiers,
// command previews, arguments, raw user agents or runtime error text enter it.
var diagnosticVersion = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)
var diagnosticKinds = [...]string{"command", "mcp", "dynamic", "file_change", "collaboration", "other"}
var diagnosticReasons = [...]string{"profile_disabled", "thread_untracked", "non_command", "mesh_unavailable", "start_turn_mismatch", "invalid_command", "queue_accepted", "queue_busy", "writer_busy", "socket_replaced", "write_failed", "write_sent", "invalid_tool"}

const (
	diagProfileDisabled = iota
	diagThreadUntracked
	diagNonCommand
	diagMeshUnavailable
	diagStartTurnMismatch
	diagInvalidCommand
	diagQueueAccepted
	diagQueueBusy
	diagWriterBusy
	diagSocketReplaced
	diagWriteFailed
	diagWriteSent
	diagInvalidTool
)

type activityDiagnosticReport struct {
	connection   *activityConnectionDiagnostics
	kind, reason int
}
type activityDiagnosticReporter struct {
	queue chan activityDiagnosticReport
	done  chan struct{}
}
type activityConnectionDiagnostics struct {
	version  string
	enabled  bool
	reporter *activityDiagnosticReporter
	kinds    [len(diagnosticKinds) * 2]atomic.Uint64
	reasons  [len(diagnosticReasons)]atomic.Uint64
}

func normalizedActivityVersion(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) > 0 && len(fields[0]) <= 128 {
		parts := strings.Split(fields[0], "/")
		if len(parts) == 2 && diagnosticVersion.MatchString(parts[1]) {
			return parts[1]
		}
	}
	return "unrecognized"
}

// Exactly one worker per Bridge lifetime. A blocked log sink cannot stall the
// AppServer reader or command/control writer; excess diagnostic reports drop.
// independentActivityDiagnosticSink never takes the package-default logger lock.
// It still shares the OS stderr destination: a wedged OS sink can affect any
// writer using that destination, which diagnostics cannot promise to eliminate.
func independentActivityDiagnosticSink(w io.Writer) func(string) {
	logger := log.New(w, "", log.LstdFlags)
	return func(line string) { logger.Print(line) }
}

func newActivityDiagnosticReporter(ctx context.Context, emit func(string)) *activityDiagnosticReporter {
	r := &activityDiagnosticReporter{queue: make(chan activityDiagnosticReport, 16), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		for {
			select {
			case <-ctx.Done():
				return
			case report := <-r.queue:
				emit(report.line())
			}
		}
	}()
	return r
}
func (d *activityConnectionDiagnostics) report(kind, reason int) {
	if d == nil || d.reporter == nil {
		return
	}
	select {
	case d.reporter.queue <- activityDiagnosticReport{d, kind, reason}:
	default:
	}
}
func (d *activityConnectionDiagnostics) noteKind(kind string, phase string) {
	if d == nil {
		return
	}
	k := 5
	switch kind {
	case "commandExecution":
		k = 0
	case "mcpToolCall":
		k = 1
	case "dynamicToolCall":
		k = 2
	case "fileChange":
		k = 3
	case "collabAgentToolCall", "subAgentActivity":
		k = 4
	}
	if phase == "completed" {
		k += len(diagnosticKinds)
	}
	if d.kinds[k].Add(1) == 1 {
		d.report(k, -1)
	}
}
func (d *activityConnectionDiagnostics) noteReason(reason int) {
	if d != nil && d.reasons[reason].Add(1) == 1 {
		d.report(-1, reason)
	}
}
func (r activityDiagnosticReport) line() string {
	d := r.connection
	prefix := fmt.Sprintf("activity diagnostics version=%s profile_enabled=%t", d.version, d.enabled)
	if r.kind >= 0 {
		k := r.kind % len(diagnosticKinds)
		phase := "started"
		if r.kind >= len(diagnosticKinds) {
			phase = "completed"
		}
		return fmt.Sprintf("%s live_kind=%s phase=%s count_at_report=%d", prefix, diagnosticKinds[k], phase, d.kinds[r.kind].Load())
	}
	if r.reason >= 0 {
		return fmt.Sprintf("%s disposition=%s count_at_report=%d", prefix, diagnosticReasons[r.reason], d.reasons[r.reason].Load())
	}
	return prefix + " initialized=true"
}
func (b *Bridge) initializeActivityDiagnostics(raw string) {
	b.activityDiagnosticOnce.Do(func() {
		if b.activityReporter == nil {
			b.activityReporter = newActivityDiagnosticReporter(b.ctx, independentActivityDiagnosticSink(os.Stderr))
		}
	})
	d := &activityConnectionDiagnostics{version: normalizedActivityVersion(raw), enabled: commandProfileSupported(raw), reporter: b.activityReporter}
	b.activityDiagnostics.Store(d)
	d.report(-1, -1)
}
