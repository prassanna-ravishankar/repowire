package proto

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func toolFixture(t *testing.T) ToolObservation {
	t.Helper()
	server := "fixture-server"
	return ToolObservation{Type: FrameActivity, Profile: MCPProfile, RuntimeSessionID: "thread", TurnID: "turn", ItemID: "item", Phase: "started", Status: "inProgress", Server: &server, Tool: "fixture-tool", InputOmitted: true, ResultTextOmitted: true, ErrorTextOmitted: true}
}
func TestToolSourceFixtureFramesAndStates(t *testing.T) {
	raw, err := os.ReadFile("testdata/tool-activity-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Fixtures []struct {
			Name          string
			ExpectedFrame ToolObservation `json:"expected_frame"`
			ExpectedState CommandState    `json:"expected_state"`
		}
	}
	if json.Unmarshal(raw, &data) != nil {
		t.Fatal("fixture shape")
	}
	for _, f := range data.Fixtures {
		t.Run(f.Name, func(t *testing.T) {
			encoded, _ := json.Marshal(f.ExpectedFrame)
			o, err := DecodeToolObservation(encoded)
			if err != nil {
				t.Fatal(err)
			}
			if o.State() != f.ExpectedState {
				t.Fatalf("state %+v want %+v", o.State(), f.ExpectedState)
			}
			if _, err := DecodeCommandObservation(encoded); err == nil {
				t.Fatal("old command decoder accepted new profile")
			}
			union, err := DecodeActivityObservation(encoded)
			if err != nil || union.Kind() != o.Kind() {
				t.Fatal("union dispatch", err)
			}
		})
	}
}
func TestToolStrictNullableAndUnknownFields(t *testing.T) {
	o := toolFixture(t)
	raw, _ := json.Marshal(o)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for _, key := range []string{"success", "error_present", "labels_limited", "source_inconsistent", "input_omitted"} {
		original := fields[key]
		delete(fields, key)
		bad, _ := json.Marshal(fields)
		if _, err := DecodeToolObservation(bad); err == nil {
			t.Fatalf("missing %s accepted", key)
		}
		fields[key] = original
	}
	for _, key := range []string{"labels_limited", "source_inconsistent"} {
		original := fields[key]
		fields[key] = json.RawMessage("null")
		bad, _ := json.Marshal(fields)
		if _, err := DecodeToolObservation(bad); err == nil {
			t.Fatalf("null boolean %s accepted", key)
		}
		fields[key] = original
	}
	for _, extra := range []string{`,"arguments":{"ENV_SENTINEL":"x"}`, `,"result":"SECRET"`, `,"LABELS_LIMITED":false`, `,"profile":"codex-mcp-v1"`} {
		bad := append(append([]byte{}, raw[:len(raw)-1]...), []byte(extra+"}")...)
		if _, err := DecodeToolObservation(bad); err == nil {
			t.Fatal("unknown/duplicate field accepted")
		}
	}
	fields["success"] = json.RawMessage(`"true"`)
	bad, _ := json.Marshal(fields)
	if _, err := DecodeToolObservation(bad); err == nil {
		t.Fatal("malformed bool accepted")
	}
}
func TestToolIdentityAndLabelBounds(t *testing.T) {
	o := toolFixture(t)
	for _, id := range []string{"", strings.Repeat("a", 129), "line\nbreak", "nul\x00"} {
		bad := o
		bad.ItemID = id
		if bad.Validate() == nil {
			t.Fatal("invalid identity")
		}
	}
	name, cut := BoundToolLabel(strings.Repeat("🙂", 40) + "\n")
	if !cut || len(name) > 128 || !strings.HasPrefix(name, "🙂") {
		t.Fatal("UTF8 bound")
	}
	name, cut = BoundToolLabel("tool\nname")
	if name != "tool name" || !cut {
		t.Fatal("control bound")
	}
	if o.SubjectID("machine", "session") == o.SubjectID("other", "session") {
		t.Fatal("outer namespace collision")
	}
	dynamic := o
	dynamic.Profile = DynamicProfile
	dynamic.Server = nil
	if o.SubjectID("machine", "session") == dynamic.SubjectID("machine", "session") {
		t.Fatal("family identity collision")
	}
	end := o
	end.Phase = "completed"
	if o.EventID("machine", "session") == end.EventID("machine", "session") || end.StartedEventID("machine", "session") != o.EventID("machine", "session") {
		t.Fatal("phase identity")
	}
	drift := o
	drift.Tool = "other-label"
	if o.SubjectID("machine", "session") != drift.SubjectID("machine", "session") {
		t.Fatal("display label became identity")
	}
}
func TestToolGoldenIdentities(t *testing.T) {
	raw, _ := os.ReadFile("testdata/tool-activity-v1.json")
	var fixtures struct {
		Golden []struct{ Kind, Subject, Started, Completed string } `json:"golden_identity_examples"`
	}
	if json.Unmarshal(raw, &fixtures) != nil {
		t.Fatal("shape")
	}
	for _, g := range fixtures.Golden {
		o := toolFixture(t)
		o.RuntimeSessionID = "fixture-thread"
		o.TurnID = "fixture-turn"
		o.ItemID = "fixture-item"
		if g.Kind == "dynamic" {
			o.Profile = DynamicProfile
			o.Server = nil
		}
		if o.SubjectID("observed-fixture-machine", "fixture-durable") != g.Subject || o.EventID("observed-fixture-machine", "fixture-durable") != g.Started {
			t.Fatal("golden start", g.Kind)
		}
		o.Phase = "completed"
		if o.EventID("observed-fixture-machine", "fixture-durable") != g.Completed {
			t.Fatal("golden end", g.Kind)
		}
	}
}
func TestToolSourceInconsistencyStickyDistinctFromConflict(t *testing.T) {
	start := ToolEvidence{State: CommandState{Lifecycle: "running", Outcome: "unknown"}, SourceInconsistent: true}
	end := ToolEvidence{State: CommandState{Lifecycle: "ended", Outcome: "succeeded"}}
	for _, order := range [][2]ToolEvidence{{start, end}, {end, start}} {
		merged := MergeToolEvidence(order[0], order[1])
		if !merged.SourceInconsistent || merged.State.Outcome != "unknown" || merged.State.Lifecycle != "ended" || merged.State.Conflict {
			t.Fatalf("source fact lost/confused %+v", merged)
		}
		merged = MergeToolEvidence(merged, end)
		if !merged.SourceInconsistent || merged.State.Outcome != "unknown" {
			t.Fatal("replay erased inconsistency")
		}
	}
	conflict := ToolEvidence{State: CommandState{Lifecycle: "unknown", Outcome: "unknown", Conflict: true}}
	merged := MergeToolEvidence(end, conflict)
	if !merged.State.Conflict || merged.SourceInconsistent || merged.State.Outcome != "unknown" {
		t.Fatal("journal/source flags conflated")
	}
}
