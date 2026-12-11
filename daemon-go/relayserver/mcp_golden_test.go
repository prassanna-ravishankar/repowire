package relayserver

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// relayToolsGolden is the relay MCP surface native serves byte for byte
// (relay-native/src/mcp): what initialize and tools/list answer. Go is its
// source until the Go relay retires; then the file is the source and this
// test goes with relayserver. REPOWIRE_UPDATE_GOLDEN=1 rewrites it.
const relayToolsGolden = "../../relay-native/src/mcp/relay-tools.json"

var connectedAt = regexp.MustCompile(`(connected_at\\?":\\?")[^"\\]+`)

func TestRelayMCPGolden(t *testing.T) {
	f := newAuthFixture(t)
	access := f.tokens(t, oauthRead+" "+oauthWrite)["access_token"].(string)
	status, init := f.rpc(t, access, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "golden", "version": "1"}})
	if status != 200 || init["error"] != nil {
		t.Fatalf("initialize %d %v", status, init)
	}
	status, tools := f.rpc(t, access, "tools/list", map[string]any{})
	if status != 200 || tools["error"] != nil {
		t.Fatalf("tools/list %d %v", status, tools)
	}
	// Two calls pin a result's framing: a success (machines, the fixture's
	// one daemon) and a tool error (peers on a machine that is not online).
	calls := map[string]any{}
	// The rest pin Go's argument validation: an unknown argument, a missing
	// required one, and one of the wrong type.
	for name, args := range map[string]map[string]any{
		"machines": {}, "peers": {"machine": "nowhere"},
		"peers extra": {"bogus": 1}, "send missing": {"to": "x"}, "wait type": {"message_id": 5},
	} {
		status, res := f.rpc(t, access, "tools/call", map[string]any{"name": strings.Fields(name)[0], "arguments": args})
		if status != 200 || res["error"] != nil {
			t.Fatalf("tools/call %s %d %v", name, status, res)
		}
		calls[name] = res["result"]
	}
	// An unknown tool is a JSON-RPC error, not a tool error.
	status, unknown := f.rpc(t, access, "tools/call", map[string]any{"name": "nope", "arguments": map[string]any{}})
	if status != 200 || unknown["error"] == nil {
		t.Fatalf("unknown tool %d %v", status, unknown)
	}
	calls["unknown tool"] = unknown["error"]
	got := map[string]any{"initialize": init["result"], "tools": tools["result"].(map[string]any)["tools"], "calls": calls, "machine_tool_keys": proto.MachineToolKeys()}
	// connected_at is the clock's; pin its place, not its value.
	gb, _ := json.Marshal(got)
	gb = connectedAt.ReplaceAll(gb, []byte("${1}2026-01-01T00:00:00Z"))
	var have map[string]any
	_ = json.Unmarshal(gb, &have)
	if os.Getenv("REPOWIRE_UPDATE_GOLDEN") == "1" {
		b, _ := json.MarshalIndent(have, "", "  ")
		if err := os.WriteFile(relayToolsGolden, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	b, err := os.ReadFile(relayToolsGolden)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("relay MCP surface drifted from %s: rerun with REPOWIRE_UPDATE_GOLDEN=1 and port the change to relay-native\ngot:  %s", relayToolsGolden, gb)
	}
}
