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

// relayUA is the User-Agent of the last key call the test relay served.
var relayUA atomic.Value

// rotateSetup writes a config whose relay is an in-process relay and whose
// daemon is daemonURL (empty: nothing listening), and returns the relay's
// base URL and a count of the requests it served.
func rotateSetup(t *testing.T, daemonURL string) (string, string, *atomic.Int32) {
	t.Helper()
	return rotateSetupWith(t, daemonURL, nil)
}

// rotateSetupWith is rotateSetup whose relay handler wrap wraps, when set.
func rotateSetupWith(t *testing.T, daemonURL string, wrap func(http.Handler) http.Handler) (string, string, *atomic.Int32) {
	t.Helper()
	for _, name := range []string{"REPOWIRE_API_KEY", "REPOWIRE_RELAY__API_KEY", "REPOWIRE_RELAY_API_KEY", "REPOWIRE_DAEMON__PORT", "REPOWIRE_DAEMON__HOST", "REPOWIRE_AUTH_TOKEN"} {
		t.Setenv(name, "")
	}
	var calls atomic.Int32
	relayUA.Store("")
	server := relayserver.New("")
	if err := server.EnableShareStore(filepath.Join(t.TempDir(), "relay.db")); err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	if wrap != nil {
		handler = wrap(handler)
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if strings.HasPrefix(r.URL.Path, "/api/v1/keys/") {
			relayUA.Store(r.Header.Get("User-Agent"))
		}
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
// never printed, only its last four characters. With --overlap the old key
// keeps working through it. With no daemon running there is nothing to
// reload. The calls name the CLI (the relay's edge refuses some generic
// client names).
func TestRotateKeySavesTheNewKeyAndNeverPrintsIt(t *testing.T) {
	relay, path, _ := rotateSetup(t, "")
	outFile := filepath.Join(t.TempDir(), "new-key")
	var code int
	stdout, stderr := captureOutput(t, func() { code = runRotateKey([]string{"--overlap", "2h", "--out-file", outFile}) })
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
	if !strings.Contains(stdout, "--end-overlap") || strings.Contains(stdout, "does not take --overlap") {
		t.Fatalf("output = %s; want how to end the overlap, and a relay that took it", stdout)
	}
	if ua, _ := relayUA.Load().(string); ua != "repowire/"+Version {
		t.Fatalf("User-Agent = %q, want repowire/%s", ua, Version)
	}
}

// Rotate is rotate: with no flag the old key is revoked once the new one is
// saved (no daemon running: it starts with the new key).
func TestRotateKeyRevokesTheOldKeyByDefault(t *testing.T) {
	relay, path, _ := rotateSetup(t, "")
	var code int
	stdout, stderr := captureOutput(t, func() { code = runRotateKey(nil) })
	key := savedRelayKey(t, path)
	if code != 0 || !strings.Contains(stdout, "The old key is revoked") {
		t.Fatalf("rotate-key = %d\n%s%s", code, stdout, stderr)
	}
	if keyWorks(t, relay, rotateOldKey) || !keyWorks(t, relay, key) {
		t.Fatal("the old key must be revoked and the new one work")
	}
}

// --end-overlap ends an earlier --overlap; run again, there is none to end.
func TestRotateKeyEndOverlap(t *testing.T) {
	relay, path, _ := rotateSetup(t, "")
	captureOutput(t, func() { runRotateKey([]string{"--overlap", "30m"}) })
	if !keyWorks(t, relay, rotateOldKey) {
		t.Fatal("the old key must work during the overlap")
	}
	var code int
	stdout, stderr := captureOutput(t, func() { code = runRotateKey([]string{"--end-overlap"}) })
	if code != 0 || !strings.Contains(stdout, "Revoked 1 old key") || keyWorks(t, relay, rotateOldKey) || !keyWorks(t, relay, savedRelayKey(t, path)) {
		t.Fatalf("--end-overlap = %d, old key works %v\n%s%s", code, keyWorks(t, relay, rotateOldKey), stdout, stderr)
	}
	stdout, _ = captureOutput(t, func() { code = runRotateKey([]string{"--end-overlap"}) })
	if code != 0 || !strings.Contains(stdout, "no overlap to end") {
		t.Fatalf("second --end-overlap = %d\n%s", code, stdout)
	}
}

// A bad --overlap, or flags that don't go together, are refused before the
// relay is called.
func TestRotateKeyRefusesBadFlags(t *testing.T) {
	for _, argv := range [][]string{{"--overlap", "25h"}, {"--overlap", "0s"}, {"--overlap", "soon"}, {"--overlap", "1h", "--now"}, {"--end-overlap", "--keep-shares"}, {"--end-overlap", "--overlap", "1h"}} {
		relay, _, calls := rotateSetup(t, "")
		var code int
		captureOutput(t, func() { code = runRotateKey(argv) })
		if code == 0 || calls.Load() != 0 || !keyWorks(t, relay, rotateOldKey) {
			t.Fatalf("%v = %d after %d relay calls; want refused before any", argv, code, calls.Load())
		}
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
		argv := []string{}
		if accepts {
			argv = []string{"--now"} // the hidden alias of the default, for one release
		}
		stdout, stderr := captureOutput(t, func() { code = runRotateKey(argv) })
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

// The rotation lists the phones registered for push, which it keeps, so an
// unknown one stands out; it removes none. A daemon that is not running
// cannot list them, and the output says where to look.
func TestRotateKeyListsPushDevices(t *testing.T) {
	const devices = `{"devices":[{"token":"aa11","environment":"production","name":"Test iPhone","registered_at":"2026-12-08T10:00:00Z"},{"token":"bb22","environment":"sandbox","name":"","registered_at":"2026-12-01T09:00:00Z"}]}`
	for _, body := range []string{devices, `{"devices":[]}`} {
		var deleted atomic.Int32
		daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodDelete:
				deleted.Add(1)
			case r.URL.Path == "/relay/reload-key":
				_, _ = w.Write([]byte(`{"changed":true}`))
			case r.Method == http.MethodGet && r.URL.Path == "/push/devices":
				_, _ = w.Write([]byte(body))
			default:
				http.NotFound(w, r)
			}
		}))
		rotateSetup(t, daemon.URL)
		var code int
		stdout, stderr := captureOutput(t, func() { code = runRotateKey(nil) })
		daemon.Close()
		if code != 0 || deleted.Load() != 0 {
			t.Fatalf("rotate-key = %d, deletes %d\n%s%s", code, deleted.Load(), stdout, stderr)
		}
		if body == devices {
			for _, want := range []string{"2 phone(s) registered for push", "Test iPhone (production), last registered 2026-12-08T10:00:00Z, token aa11", "(no name) (sandbox), last registered 2026-12-01T09:00:00Z, token bb22", "DELETE /push/devices/{token}"} {
				if !strings.Contains(stdout, want) {
					t.Fatalf("output lacks %q:\n%s", want, stdout)
				}
			}
		} else if !strings.Contains(stdout, "No phones are registered for push") {
			t.Fatalf("output lacks the empty list:\n%s", stdout)
		}
	}
	rotateSetup(t, "")
	stdout, _ := captureOutput(t, func() { runRotateKey(nil) })
	if !strings.Contains(stdout, "Push devices could not be listed: check the daemon's GET /push/devices") {
		t.Fatalf("no daemon: output lacks where to look:\n%s", stdout)
	}
}
