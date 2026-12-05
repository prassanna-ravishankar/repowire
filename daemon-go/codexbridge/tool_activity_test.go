package codexbridge

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

func TestToolSourceDerivedMapping(t *testing.T) {
	raw, err := os.ReadFile("../proto/testdata/tool-activity-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Fixtures []struct {
			Name    string
			Version string `json:"initialized_version"`
			Source  struct {
				Method string
				Params map[string]any
			} `json:"source_notification"`
			Frame     proto.ToolObservation `json:"expected_frame"`
			Sentinels []string              `json:"expected_body_sentinels_absent"`
		}
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	for _, f := range data.Fixtures {
		t.Run(f.Name, func(t *testing.T) {
			if !commandProfileSupported("codex/" + f.Version) {
				t.Fatal("verified version disabled")
			}
			item := f.Source.Params["item"].(map[string]any)
			got, ok := mapToolObservation(f.Source.Params["threadId"].(string), f.Source.Params["turnId"].(string), item, strings.TrimPrefix(f.Source.Method, "item/"))
			if !ok {
				t.Fatal("mapping failed")
			}
			encoded, _ := json.Marshal(got)
			expected, _ := json.Marshal(f.Frame)
			if string(encoded) != string(expected) {
				t.Fatalf("mapping mismatch\ngot %s\nwant %s", encoded, expected)
			}
			for _, sentinel := range f.Sentinels {
				if strings.Contains(string(encoded), sentinel) {
					t.Fatal("body captured")
				}
			}
		})
	}
}
func TestToolNullableFactsAndNoJSONFallback(t *testing.T) {
	item := map[string]any{"type": "mcpToolCall", "id": "i", "server": "s", "tool": "t", "status": "completed", "arguments": map[string]any{"secret": "SECRET"}, "error": nil}
	o, ok := mapToolObservation("r", "t", item, "completed")
	if !ok || o.ErrorPresent == nil || *o.ErrorPresent {
		t.Fatal("explicit null error not false")
	}
	delete(item, "error")
	o, ok = mapToolObservation("r", "t", item, "completed")
	if !ok || o.ErrorPresent != nil {
		t.Fatal("missing error became false")
	}
	item["error"] = false
	o, ok = mapToolObservation("r", "t", item, "completed")
	if !ok || o.ErrorPresent != nil {
		t.Fatal("malformed error became false")
	}
	item["type"] = "dynamicToolCall"
	item["success"] = "false"
	o, ok = mapToolObservation("r", "t", item, "completed")
	if !ok || o.Success != nil || o.State().Outcome != "unknown" {
		t.Fatal("malformed success coerced")
	}
	item["success"] = false
	o, ok = mapToolObservation("r", "t", item, "completed")
	if !ok || !o.SourceInconsistent || o.State().Outcome != "unknown" {
		t.Fatal("contradiction erased")
	}
	item["tool"] = map[string]any{"name": "t"}
	if _, ok = mapToolObservation("r", "t", item, "completed"); ok {
		t.Fatal("JSON label fallback")
	}
}

func TestToolOmittedBodyCannotChangeFrameOrIdentity(t *testing.T) {
	item := map[string]any{"type": "mcpToolCall", "id": "item", "server": "s", "tool": "t", "status": "failed", "error": map[string]any{"message": "first error"}, "arguments": map[string]any{"secret": "first"}}
	first, ok := mapToolObservation("runtime", "turn", item, "completed")
	if !ok {
		t.Fatal("first mapping")
	}
	item["arguments"] = map[string]any{"env": "ENV_SENTINEL"}
	item["result"] = map[string]any{"content": "RESULT_SENTINEL"}
	item["error"] = map[string]any{"message": "other ERROR_SENTINEL"}
	second, ok := mapToolObservation("runtime", "turn", item, "completed")
	if !ok {
		t.Fatal("second mapping")
	}
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) || first.EventID("m", "s") != second.EventID("m", "s") {
		t.Fatal("omitted body changed metadata observation")
	}
}
