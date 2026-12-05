package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func commandFixture() CommandObservation {
	return CommandObservation{Type: FrameActivity, Profile: CommandProfile, RuntimeSessionID: "thread", TurnID: "turn", ItemID: "item", Phase: "started", Status: "inProgress", Command: "test"}
}
func TestActivityIdentityAndLifecycle(t *testing.T) {
	o := commandFixture()
	start := o.EventID("machine", "session")
	subject := o.SubjectID("machine", "session")
	o.Phase = "completed"
	o.Status = "completed"
	if o.EventID("machine", "session") == start || o.SubjectID("machine", "session") != subject {
		t.Fatal("phase is observation, not subject identity")
	}
	for _, scope := range []struct{ machine, session string }{{"other", "session"}, {"machine", "other"}} {
		if o.SubjectID(scope.machine, scope.session) == subject {
			t.Fatal("scope lost")
		}
	}
	if s := o.State(); s.Outcome != "unknown" || s.Lifecycle != "ended" {
		t.Fatal(s)
	}
	n := 7
	o.ExitCode = &n
	if o.State().Outcome != "failed" {
		t.Fatal("nonzero completed exit is failure")
	}
	prior := o.State()
	o.Phase = "started"
	o.Status = "inProgress"
	o.ExitCode = nil
	if MergeCommandState(prior, o.State()) != prior {
		t.Fatal("late start reopened result")
	}
	if !MergeCommandState(prior, CommandState{Lifecycle: "ended", Outcome: "succeeded"}).Conflict {
		t.Fatal("terminal drift hidden")
	}
}
func TestActivityStrictDecodeAndBounds(t *testing.T) {
	o := commandFixture()
	raw, _ := json.Marshal(o)
	if _, err := DecodeCommandObservation(raw); err != nil {
		t.Fatal(err)
	}
	spoof := strings.TrimSuffix(string(raw), "}") + `,"peer_id":"other"}`
	if _, err := DecodeCommandObservation([]byte(spoof)); err == nil {
		t.Fatal("ownership spoof accepted")
	}
	o.ItemID = ""
	raw, _ = json.Marshal(o)
	if _, err := DecodeCommandObservation(raw); err == nil {
		t.Fatal("missing identity")
	}
	value, cut := BoundActivityText(strings.Repeat("雪", 2000), CommandLimit)
	if !cut || len(value) > CommandLimit || !utf8.ValidString(value) {
		t.Fatal("invalid byte bound")
	}
	o = commandFixture()
	o.Status = "unknown"
	if o.Validate() == nil {
		t.Fatal("unknown start status")
	}
}
func TestActivityEscapedWireBudget(t *testing.T) {
	o := commandFixture()
	o.Phase = "completed"
	o.Status = "completed"
	output := strings.Repeat("<", OutputLimit)
	o.Output = &output
	o.Command = strings.Repeat("&", CommandLimit)
	o = BoundCommandEnvelope(o)
	raw, _ := json.Marshal(o)
	if len(raw) > ActivityLimit || !o.OutputTruncated {
		t.Fatal("escaping exceeded wire cap")
	}
	if _, err := DecodeCommandObservation(raw); err != nil {
		t.Fatal(err)
	}
}

func TestActivityDurableConflictState(t *testing.T) {
	prior := CommandState{Lifecycle: "ended", Outcome: "succeeded"}
	marker := CommandState{Lifecycle: "unknown", Outcome: "unknown", Conflict: true}
	merged := MergeCommandState(prior, marker)
	if merged.Outcome != "unknown" || !merged.Conflict || merged.Lifecycle != "ended" {
		t.Fatal(merged)
	}
	if !MergeCommandState(merged, prior).Conflict {
		t.Fatal("later replay hid conflict")
	}
}
