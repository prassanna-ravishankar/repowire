package codexbridge

import (
	"bytes"
	"encoding/json"
	"github.com/repowire/repowire/daemon-go/proto"
	"os"
	"reflect"
	"testing"
)

func TestToolResultSourceNotificationFixtures(t *testing.T) {
	raw, err := os.ReadFile("../proto/testdata/tool-result-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Cases []struct {
			Name         string
			Notification struct {
				Method string
				Params struct {
					ThreadID string `json:"threadId"`
					TurnID   string `json:"turnId"`
					Item     map[string]any
				}
			} `json:"source_notification"`
			Frame proto.ToolResultObservation `json:"expected_frame_before_encoded_rebound"`
		}
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	for _, f := range data.Cases {
		t.Run(f.Name, func(t *testing.T) {
			phase := "completed"
			if f.Notification.Method == "item/started" {
				phase = "started"
			}
			got, ok := mapToolResultObservation(f.Notification.Params.ThreadID, f.Notification.Params.TurnID, f.Notification.Params.Item, phase)
			if !ok {
				t.Fatal("mapper rejected")
			}
			want, ok := proto.BoundToolResultEnvelope(f.Frame)
			if !ok {
				t.Fatal("expected invalid")
			}
			if !reflect.DeepEqual(got, want) {
				a, _ := json.Marshal(got)
				b, _ := json.Marshal(want)
				t.Fatalf("got %s\nwant %s", a, b)
			}
			wire, _ := json.Marshal(got)
			for _, secret := range []string{"ARGUMENT_SENTINEL", "ENV_SENTINEL", "FORMAL_STRUCTURED_SENTINEL", "FORMAL_META_SENTINEL", "FORMAL_ERROR_SENTINEL"} {
				if bytes.Contains(wire, []byte(secret)) {
					t.Fatalf("captured nonallowlisted %s", secret)
				}
			}
		})
	}
}
