package relayserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"sync"
	"testing"

	"github.com/coder/websocket/wsjson"
)

// The relay's MCP tools against a scripted daemon. relay-native replays the
// same script (test/fixtures/mcp-script.json) and must match this golden:
// what reached the daemon, and what each tool returned. Regenerate with
// REPOWIRE_UPDATE_GOLDEN=1.
const (
	mcpScript       = "../../relay-native/test/fixtures/mcp-script.json"
	mcpScriptGolden = "../../relay-native/test/fixtures/mcp-script.golden.json"
)

type scriptAnswer struct {
	Status int `json:"status"`
	Body   any `json:"body"`
}

type scriptScenario struct {
	Name   string                  `json:"name"`
	Tool   string                  `json:"tool"`
	Args   map[string]any          `json:"args"`
	Daemon map[string]scriptAnswer `json:"daemon"`
}

// The connection's sender ("relay-mcp-" + grant id) differs per run.
var senderID = regexp.MustCompile(`relay-mcp-[A-Za-z0-9_-]+`)

func TestRelayMCPScript(t *testing.T) {
	raw, err := os.ReadFile(mcpScript)
	if err != nil {
		t.Fatal(err)
	}
	var script struct {
		Scenarios []scriptScenario `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}
	f := newAuthFixture(t)
	access := f.tokens(t, oauthRead+" "+oauthWrite)["access_token"].(string)
	conn, _, err := dialMachine(t, f.http.URL, f.key, "desk", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	waitForDaemon(t, f.http.URL, f.key, "desk")

	var mu sync.Mutex
	var current scriptScenario
	var seen []map[string]any
	go func() {
		for {
			var msg map[string]any
			if wsjson.Read(context.Background(), conn, &msg) != nil {
				return
			}
			if msg["type"] != "http_request" {
				continue
			}
			body, _ := base64.StdEncoding.DecodeString(msg["body"].(string))
			query, _ := msg["query_string"].(string)
			key := senderID.ReplaceAllString(msg["method"].(string)+" "+msg["path"].(string)+queryPart(query), "SENDER")
			got := map[string]any{"request": key, "body": senderID.ReplaceAllString(string(body), "SENDER")}
			if headers, ok := msg["headers"].(map[string]any); ok {
				if v, ok := headers[TunnelTimeoutHeader]; ok {
					got["timeout"] = v
				}
			}
			mu.Lock()
			seen = append(seen, got)
			answer, ok := current.Daemon[key]
			mu.Unlock()
			if !ok {
				answer = scriptAnswer{Status: 599, Body: map[string]any{"detail": "unscripted"}}
			}
			out, _ := json.Marshal(answer.Body)
			_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_response", "request_id": msg["request_id"], "status": answer.Status,
				"headers": map[string]string{"Content-Type": "application/json"}, "body": base64.StdEncoding.EncodeToString(out)})
		}
	}()

	results := []map[string]any{}
	for _, sc := range script.Scenarios {
		mu.Lock()
		current, seen = sc, nil
		mu.Unlock()
		status, res := f.rpc(t, access, "tools/call", map[string]any{"name": sc.Tool, "arguments": sc.Args})
		if status != 200 || res["error"] != nil {
			t.Fatalf("%s: %d %v", sc.Name, status, res)
		}
		mu.Lock()
		requests := seen
		mu.Unlock()
		if requests == nil {
			requests = []map[string]any{}
		}
		results = append(results, map[string]any{"name": sc.Name, "requests": requests, "result": res["result"]})
	}
	var have []any
	b, _ := json.Marshal(results)
	_ = json.Unmarshal(b, &have)
	if os.Getenv("REPOWIRE_UPDATE_GOLDEN") == "1" {
		out, _ := json.MarshalIndent(have, "", "  ")
		if err := os.WriteFile(mcpScriptGolden, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(mcpScriptGolden)
	if err != nil {
		t.Fatalf("%v; regenerate with REPOWIRE_UPDATE_GOLDEN=1", err)
	}
	var want []any
	if err := json.Unmarshal(golden, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("%s is stale: regenerate with REPOWIRE_UPDATE_GOLDEN=1", mcpScriptGolden)
	}
}

func queryPart(q string) string {
	if q == "" {
		return ""
	}
	return "?" + q
}
