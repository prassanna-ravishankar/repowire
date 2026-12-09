package cli

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/repowire/repowire/daemon-go/relayserver"
	"gopkg.in/yaml.v3"
)

const rotateOldKey = "rw_cli-rotate-old-key-with-entropy"

// rotateSetup writes a config whose relay is an in-process relay and whose
// daemon is daemonURL (empty: nothing listening), and returns the relay's
// base URL and a count of the requests it served.
func rotateSetup(t *testing.T, daemonURL string) (string, string, *atomic.Int32) {
	t.Helper()
	for _, name := range []string{"REPOWIRE_API_KEY", "REPOWIRE_RELAY__API_KEY", "REPOWIRE_RELAY_API_KEY", "REPOWIRE_DAEMON__PORT", "REPOWIRE_DAEMON__HOST", "REPOWIRE_AUTH_TOKEN"} {
		t.Setenv(name, "")
	}
	var calls atomic.Int32
	server := relayserver.New("")
	if err := server.EnableShareStore(filepath.Join(t.TempDir(), "relay.db")); err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(relay.Close)
	host, port := "127.0.0.1", "1"
	if daemonURL != "" {
		var err error
		if host, port, err = net.SplitHostPort(strings.TrimPrefix(daemonURL, "http://")); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	body := "daemon:\n  host: " + host + "\n  port: " + port + "\nrelay:\n  enabled: true\n  url: ws" + strings.TrimPrefix(relay.URL, "http") + "\n  api_key: " + rotateOldKey + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return relay.URL, path, &calls
}

func savedRelayKey(t *testing.T, path string) string {
	t.Helper()
	data, err := readConfigMap(path)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := mapChild(data, "relay")["api_key"].(string)
	return key
}

// keyWorks reports whether the relay accepts key.
func keyWorks(t *testing.T, relay, key string) bool {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, relay+"/api/v1/daemons", nil)
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// The new key goes to config.yaml and the --out-file (both 0600) and is
// never printed, only its last four characters. Without --now the old key
// keeps working through the overlap. With no daemon running there is
// nothing to reload.
func TestRotateKeySavesTheNewKeyAndNeverPrintsIt(t *testing.T) {
	relay, path, _ := rotateSetup(t, "")
	outFile := filepath.Join(t.TempDir(), "new-key")
	var code int
	stdout, stderr := captureOutput(t, func() { code = runRotateKey([]string{"--out-file", outFile}) })
	if code != 0 {
		t.Fatalf("rotate-key = %d\n%s%s", code, stdout, stderr)
	}
	key := savedRelayKey(t, path)
	if key == rotateOldKey || !strings.HasPrefix(key, "rw_") {
		t.Fatalf("config.yaml key = %q, want a new key", key)
	}
	written, err := os.ReadFile(outFile)
	if err != nil || strings.TrimSpace(string(written)) != key {
		t.Fatalf("--out-file holds %q, %v; want the new key", written, err)
	}
	for _, file := range []string{path, outFile} {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v, %v; want 0600", file, info.Mode().Perm(), err)
		}
	}
	if strings.Contains(stdout+stderr, key) || !strings.Contains(stdout, key[len(key)-4:]) {
		t.Fatalf("output must name only the key's last four characters:\n%s%s", stdout, stderr)
	}
	if !strings.Contains(stdout, "not running") || !strings.Contains(stdout, "The old key works until") {
		t.Fatalf("output = %s; want the daemon not running and the overlap's end", stdout)
	}
	if !keyWorks(t, relay, rotateOldKey) || !keyWorks(t, relay, key) {
		t.Fatal("both keys must work during the overlap")
	}
}

// --now revokes the old key once the daemon has taken the new one; when the
// daemon refuses it, the old key is left working, or this machine would be
// cut off until a restart.
func TestRotateKeyNowWaitsForTheDaemon(t *testing.T) {
	for _, accepts := range []bool{true, false} {
		daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/relay/reload-key" {
				http.NotFound(w, r)
				return
			}
			if !accepts {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"detail":"the relay is not enabled on this daemon"}`))
				return
			}
			_, _ = w.Write([]byte(`{"changed":true}`))
		}))
		relay, path, _ := rotateSetup(t, daemon.URL)
		var code int
		stdout, stderr := captureOutput(t, func() { code = runRotateKey([]string{"--now"}) })
		daemon.Close()
		key := savedRelayKey(t, path)
		if !keyWorks(t, relay, key) {
			t.Fatalf("accepts=%v: the new key does not work", accepts)
		}
		if accepts {
			if code != 0 || keyWorks(t, relay, rotateOldKey) || !strings.Contains(stdout, "The old key is revoked") {
				t.Fatalf("daemon took the key: code %d, old key works %v\n%s%s", code, keyWorks(t, relay, rotateOldKey), stdout, stderr)
			}
		} else if code != 1 || !keyWorks(t, relay, rotateOldKey) || !strings.Contains(stdout, "NOT revoked") {
			t.Fatalf("daemon refused the key: code %d, old key works %v\n%s%s", code, keyWorks(t, relay, rotateOldKey), stdout, stderr)
		}
	}
}

// A key from the environment is not config.yaml's to rotate: refused
// before the relay is called.
func TestRotateKeyRefusesAKeyFromTheEnvironment(t *testing.T) {
	_, path, calls := rotateSetup(t, "")
	t.Setenv("REPOWIRE_RELAY__API_KEY", "rw_cli-rotate-env-key-with-entropy")
	var code int
	_, stderr := captureOutput(t, func() { code = runRotateKey(nil) })
	if code != 1 || !strings.Contains(stderr, "environment") || calls.Load() != 0 || savedRelayKey(t, path) != rotateOldKey {
		t.Fatalf("code %d, relay calls %d, stderr %q; want a refusal before any call", code, calls.Load(), stderr)
	}
}

// writeConfigMap replaces the file whole, keeping what it does not touch.
func TestWriteConfigMapKeepsTheRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("daemon:\n  port: 9\nrelay:\n  api_key: rw_a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, _ := readConfigMap(path)
	mapChild(data, "relay")["api_key"] = "rw_b"
	if err := writeConfigMap(path, data); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var back map[string]map[string]any
	if err := yaml.Unmarshal(raw, &back); err != nil || back["daemon"]["port"] != 9 || back["relay"]["api_key"] != "rw_b" {
		t.Fatalf("config after write = %s (%v)", raw, err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".config-*")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
}
