package proto

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestToolResultSourceFixtureFrames(t *testing.T) {
	raw, err := os.ReadFile("testdata/tool-result-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Cases []struct {
			Name  string
			Frame ToolResultObservation `json:"expected_frame_before_encoded_rebound"`
			State CommandState          `json:"expected_state"`
		}
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Cases) != 26 {
		t.Fatalf("fixture count %d", len(data.Cases))
	}
	for _, f := range data.Cases {
		t.Run(f.Name, func(t *testing.T) {
			before, _ := json.Marshal(f.Frame)
			bounded, ok := BoundToolResultEnvelope(f.Frame)
			if !ok {
				t.Fatal("bound rejected")
			}
			after, _ := json.Marshal(f.Frame)
			if !bytes.Equal(before, after) {
				t.Fatal("bound mutated input")
			}
			var wire bytes.Buffer
			if err := json.NewEncoder(&wire).Encode(bounded); err != nil {
				t.Fatal(err)
			}
			if wire.Len() > ResultObservationLimit {
				t.Fatal("actual encoder cap")
			}
			got, err := DecodeToolResultObservation(wire.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, bounded) || got.State() != f.State {
				t.Fatalf("roundtrip/state %+v", got.State())
			}
			again, ok := BoundToolResultEnvelope(f.Frame)
			if !ok || !reflect.DeepEqual(again, bounded) {
				t.Fatal("nondeterministic bound")
			}
			if _, err = DecodeToolObservation(wire.Bytes()); err == nil {
				t.Fatal("v1 accepted v2")
			}
			union, err := DecodeActivityObservation(wire.Bytes())
			if err != nil || union.Kind() != got.Kind() {
				t.Fatal("union", err)
			}
		})
	}
}
func TestToolResultStrictNestedSchema(t *testing.T) {
	m := toolFixture(t)
	o, ok := NewToolResultObservation(m, EmptyToolResultPreview(ResultNotCapturedStart, nil))
	if !ok {
		t.Fatal("fixture")
	}
	raw, _ := json.Marshal(o)
	tests := []string{
		strings.Replace(string(raw), `"success":null,`, "", 1),
		strings.Replace(string(raw), `"input_omitted":true`, `"input_omitted":null`, 1),
		strings.Replace(string(raw), `"atoms":[]`, `"atoms":null`, 1),
		strings.Replace(string(raw), `"entries_scanned":0`, `"entries_scanned":0.0`, 1),
		strings.Replace(string(raw), `"entries_scanned":0`, `"entries_scanned":null`, 1),
		strings.Replace(string(raw), `"scan_limited":false`, `"scan_limited":false,"scan_limited":false`, 1),
		strings.Replace(string(raw), `"scan_limited":false`, `"Scan_limited":false`, 1),
		strings.Replace(string(raw), `"scan_limited":false`, `"scan_limited":false,"extra":null`, 1),
	}
	for i, bad := range tests {
		if _, err := DecodeToolResultObservation([]byte(bad)); err == nil {
			t.Fatalf("accepted case %d", i)
		}
	}
}
func TestToolResultProfileIdentityAndEscapedBound(t *testing.T) {
	m := toolFixture(t)
	o, ok := NewToolResultObservation(m, EmptyToolResultPreview(ResultNotCapturedStart, nil))
	if !ok {
		t.Fatal("start")
	}
	if o.SubjectID("machine", "session") == m.SubjectID("machine", "session") || o.StartedEventID("machine", "session") == m.StartedEventID("machine", "session") {
		t.Fatal("cross-profile start authority")
	}
	m.Phase = "completed"
	m.Status = "completed"
	f := false
	m.ErrorPresent = &f
	one, zero := 1, 0
	p := ToolResultPreview{Availability: ResultAvailable, EntriesTotal: &one, EntriesScanned: 1, EntriesUnscanned: &zero, TextSeenScanned: 1, Atoms: []ResultTextAtom{{EntryIndex: 0, Text: strings.Repeat("\x01", 4096)}}}
	o, ok = NewToolResultObservation(m, p)
	if !ok {
		t.Fatal("escaped bound")
	}
	if len(o.ResultPreview.Atoms[0].Text) != 2048 || !o.ResultPreview.Atoms[0].Limited || !o.ResultPreview.Limited {
		t.Fatal("escaped byte rebound")
	}
}
