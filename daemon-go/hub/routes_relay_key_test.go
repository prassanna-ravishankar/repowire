package hub

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// After a rotation saved a new relay.api_key, the daemon reloads it: the
// shares proxy and the relay connection both use it, with no restart. A
// reload with the key unchanged swaps nothing.
func TestReloadRelayKeyTakesTheSavedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	for _, name := range []string{"REPOWIRE_API_KEY", "REPOWIRE_RELAY__API_KEY", "REPOWIRE_RELAY_API_KEY"} {
		t.Setenv(name, "")
	}
	if err := os.WriteFile(path, []byte("relay:\n  enabled: true\n  api_key: rw_reload-new-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var swapped []string
	h := newTestHub(t).WithShares(&RelayConfig{Enabled: true, URL: "wss://relay.example", APIKey: "rw_reload-old-key"}).
		WithRelayKeySwap(func(key string) { swapped = append(swapped, key) })
	for i, want := range []bool{true, false} {
		rec := httptest.NewRecorder()
		h.reloadRelayKey(rec, httptest.NewRequest(http.MethodPost, "/relay/reload-key", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != `{"changed":`+map[bool]string{true: "true", false: "false"}[want]+"}\n" {
			t.Fatalf("reload %d = %d %s, want changed %v", i, rec.Code, rec.Body, want)
		}
	}
	if len(swapped) != 1 || swapped[0] != "rw_reload-new-key" {
		t.Fatalf("swapped %v, want the new key once", swapped)
	}
	if _, key, _ := h.relayHTTPAndKey(); key != "rw_reload-new-key" {
		t.Fatalf("shares proxy key = %q, want the new key", key)
	}
}
