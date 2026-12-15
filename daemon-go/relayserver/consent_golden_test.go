package relayserver

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// consentGolden is relay-native's pinned copy of the consent page: the Go
// template rendered for each case, so the native renderer matches it byte
// for byte. Regenerate with REPOWIRE_UPDATE_GOLDEN=1.
const consentGolden = "../../relay-native/src/oauth/consent-golden.json"

type consentCase struct {
	Name     string         `json:"name"`
	View     map[string]any `json:"view"`
	Rendered string         `json:"rendered"`
}

func TestConsentPageGolden(t *testing.T) {
	hostile := `<script>alert("x")</script> & 'q' +1` + "\x00"
	cases := []consentCase{
		{Name: "read, signed out", View: map[string]any{"Name": "Claude", "Redirect": "https://claude.ai/api/mcp/auth_callback", "Request": "MTc2NTQ0|abc-_=", "LoggedIn": false, "Write": false}},
		{Name: "write, signed in", View: map[string]any{"Name": "Claude", "Redirect": "https://claude.ai/api/mcp/auth_callback", "Request": "req", "LoggedIn": true, "Write": true}},
		{Name: "refused secret", View: map[string]any{"Name": "Claude", "Redirect": "https://client.example/cb?x=1&y=2", "Request": "req", "LoggedIn": false, "Write": true, "Error": "No connected daemon matches this secret. Check the secret and ensure your daemon is online, then try again."}},
		{Name: "device key refused", View: map[string]any{"Name": "Claude", "Redirect": "https://claude.ai/api/mcp/auth_callback", "Request": "req", "LoggedIn": true, "Write": true, "Error": errConsentDeviceKey}},
		{Name: "hostile client fields", View: map[string]any{"Name": hostile, "Redirect": "javascript:" + hostile, "Request": `"><img src=x>`, "LoggedIn": false, "Write": false, "Error": hostile}},
		{Name: "unicode", View: map[string]any{"Name": "Ünïcødé ✓  ", "Redirect": "https://例え.jp/cb", "Request": "r", "LoggedIn": false, "Write": false}},
	}
	for i := range cases {
		var b strings.Builder
		if err := consentTemplate.Execute(&b, cases[i].View); err != nil {
			t.Fatal(err)
		}
		cases[i].Rendered = b.String()
	}
	if os.Getenv("REPOWIRE_UPDATE_GOLDEN") == "1" {
		out, _ := json.MarshalIndent(cases, "", "  ")
		if err := os.WriteFile(consentGolden, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(consentGolden)
	if err != nil {
		t.Fatalf("%v; regenerate with REPOWIRE_UPDATE_GOLDEN=1", err)
	}
	var want, got []any
	gb, _ := json.Marshal(cases)
	_ = json.Unmarshal(gb, &got)
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s is stale: regenerate with REPOWIRE_UPDATE_GOLDEN=1", consentGolden)
	}
}
