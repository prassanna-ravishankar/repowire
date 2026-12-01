package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

func TestACPPermissionHandlerAllowsOnlyAnsweredOption(t *testing.T) {
	asks := NewAskTracker(time.Hour)
	requestIDs := make(chan string, 1)
	handler := NewACPPermissionHandler(asks, func(kind string, data map[string]any) {
		if kind == "acp_permission_request" {
			requestIDs <- data["request_id"].(string)
		}
	})
	done := make(chan map[string]any, 1)
	go func() {
		done <- handler(proto.PeerID("repow-test-acp"), json.RawMessage(`{"sessionId":"s1","toolCall":{"title":"Run shell"},"options":[{"optionId":"allow_once","name":"Allow once"}]}`))
	}()
	var cid string
	select {
	case cid = <-requestIDs:
	case <-time.After(time.Second):
		t.Fatal("permission ask not emitted")
	}
	option := "allow_once"
	if _, err := asks.Answer(context.Background(), cid, Answer{Outcome: "answered", OptionID: &option}); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		outcome := result["outcome"].(map[string]any)
		if outcome["outcome"] != "selected" || outcome["optionId"] != option {
			t.Fatalf("unexpected ACP outcome: %#v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("permission handler did not resolve")
	}
}

// A permission request whose prompt and options are too long to show is
// cancelled at once: nothing is registered and nothing is emitted.
func TestACPPermissionHandlerCancelsATooLongRequest(t *testing.T) {
	asks := NewAskTracker(time.Hour)
	emitted := 0
	handler := NewACPPermissionHandler(asks, func(string, map[string]any) { emitted++ })
	options := make([]map[string]any, 0, 300)
	for i := 0; i < 300; i++ {
		options = append(options, map[string]any{"optionId": "o", "name": strings.Repeat("n", 250)})
	}
	raw, _ := json.Marshal(map[string]any{"sessionId": "s1", "toolCall": map[string]any{"title": "Write"}, "options": options})
	result := handler(proto.PeerID("repow-test-acp"), raw)
	if outcome := result["outcome"].(map[string]any); outcome["outcome"] != "cancelled" {
		t.Fatalf("outcome %#v, want cancelled", result)
	}
	if emitted != 0 {
		t.Fatalf("emitted %d events for a refused request", emitted)
	}
	if pending, _ := asks.PendingForPeer(context.Background(), "repow-test-acp", -1, "both"); len(pending) != 0 {
		t.Fatalf("a refused request was registered: %d asks", len(pending))
	}
}
