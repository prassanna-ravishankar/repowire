package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// pairRig is a relay that hands each pairing code it issues to codes, a
// terminal, and answer as the owner's reply.
func pairRig(t *testing.T, answer string) (string, string, chan string) {
	t.Helper()
	codes := make(chan string, 4)
	relay, path, _ := rotateSetupWith(t, "", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/pair" {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			var out struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			codes <- out.Code
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		})
	})
	wasTerm, wasInput := pairTerminal, pairInput
	pairTerminal = func() bool { return true }
	pairInput = func() io.Reader { return strings.NewReader(answer) }
	t.Cleanup(func() { pairTerminal, pairInput = wasTerm, wasInput })
	return relay, path, codes
}

func post(t *testing.T, url string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	resp, err := http.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// phone plays the phone: it claims the code pair shows and waits for its
// key. It reports what collect answered last.
func phone(t *testing.T, relay string, codes chan string, name string) chan map[string]any {
	done := make(chan map[string]any, 1)
	go func() {
		code := <-codes
		status, claim := post(t, relay+"/api/v1/pair/claim", map[string]any{"code": code, "device_name": name})
		if status != 200 {
			done <- map[string]any{"claim": status}
			return
		}
		for i := 0; i < 20; i++ {
			_, out := post(t, relay+"/api/v1/pair/collect", map[string]any{"claim_secret": claim["claim_secret"], "wait": 5})
			if out["state"] != "claimed" {
				done <- out
				return
			}
		}
		done <- map[string]any{"state": "timeout"}
	}()
	return done
}

// pair shows the code, then puts where the claim came from before the name
// the device chose, warns to deny an unexpected claim, and pairs the device
// once the owner says yes. The phone's key is its own.
func TestPairApprovesTheDeviceThatClaims(t *testing.T) {
	relay, path, codes := pairRig(t, "y\n")
	got := phone(t, relay, codes, "Prass's iPhone")
	var code int
	stdout, stderr := captureOutput(t, func() { code = runPair(nil) })
	out := <-got
	key, _ := out["api_key"].(string)
	if code != 0 || out["state"] != "collected" || key == "" {
		t.Fatalf("pair = %d, phone got %v\n%s%s", code, out, stdout, stderr)
	}
	from, name := strings.Index(stdout, "from 127.0.0.1, the same network as this computer"), strings.Index(stdout, `calling itself "Prass's iPhone"`)
	if from < 0 || name < from || !strings.Contains(stdout, "If you did not just scan or type this code on your own phone, answer N.") {
		t.Fatalf("the claim must read where it came from first, then the name, then the warning:\n%s", stdout)
	}
	if !strings.Contains(stdout, "Repowire app (Pair with your computer)") || !strings.Contains(stdout, "repowire advanced relay devices revoke ") || strings.Contains(stdout, "repowire relay ") {
		t.Fatalf("pair must name the app's button and the advanced command:\n%s", stdout)
	}
	if !strings.Contains(stdout, "\x1b[38;5;16;48;5;231m") || !strings.Contains(stdout, "Paired \"Prass's iPhone\"") {
		t.Fatalf("pair output:\n%s", stdout)
	}
	if strings.Contains(stdout+stderr, rotateOldKey) || strings.Contains(stdout+stderr, key) {
		t.Fatal("pair printed a relay key")
	}
	if !keyWorks(t, relay, key) || savedRelayKey(t, path) != rotateOldKey {
		t.Fatal("the phone's key must work, and this machine's must be unchanged")
	}

	// devices lists it; revoke signs it out.
	stdout, _ = captureOutput(t, func() { code = runDevices(nil) })
	if code != 0 || !strings.Contains(stdout, "Prass's iPhone") || !strings.Contains(stdout, out["key_id"].(string)) {
		t.Fatalf("devices = %d\n%s", code, stdout)
	}
	stdout, _ = captureOutput(t, func() { code = runDevices([]string{"revoke", out["key_id"].(string)}) })
	if code != 0 || keyWorks(t, relay, key) {
		t.Fatalf("revoke = %d, the key still works: %v\n%s", code, keyWorks(t, relay, key), stdout)
	}
	stdout, _ = captureOutput(t, func() { code = runDevices(nil) })
	if !strings.Contains(stdout, "No paired devices") {
		t.Fatalf("devices after revoke:\n%s", stdout)
	}
}

// Anything but yes denies: the phone gets nothing.
func TestPairDeniedGivesNothing(t *testing.T) {
	relay, _, codes := pairRig(t, "\n")
	got := phone(t, relay, codes, "phone")
	var code int
	stdout, _ := captureOutput(t, func() { code = runPair(nil) })
	out := <-got
	if code != 1 || out["state"] != "denied" || out["api_key"] != nil || !strings.Contains(stdout, "Denied") {
		t.Fatalf("pair = %d, phone got %v\n%s", code, out, stdout)
	}
}

// pair shows a code and asks a question: never into a pipe or a file.
func TestPairRefusesWithoutATerminal(t *testing.T) {
	_, _, calls := rotateSetup(t, "")
	was := pairTerminal
	pairTerminal = func() bool { return false }
	t.Cleanup(func() { pairTerminal = was })
	var code int
	_, stderr := captureOutput(t, func() { code = runPair(nil) })
	if code != 1 || calls.Load() != 0 || !strings.Contains(stderr, "run it in a terminal") {
		t.Fatalf("pair without a terminal = %d, %d relay calls\n%s", code, calls.Load(), stderr)
	}
}

// A rotation keeps paired phones working and says so; --revoke-devices
// revokes them.
func TestRotateKeyNamesThePairedDevices(t *testing.T) {
	relay, _, codes := pairRig(t, "y\n")
	got := phone(t, relay, codes, "phone")
	captureOutput(t, func() { runPair(nil) })
	key, _ := (<-got)["api_key"].(string)
	var code int
	stdout, _ := captureOutput(t, func() { code = runRotateKey(nil) })
	if code != 0 || !strings.Contains(stdout, "1 paired device(s) keep working") || !strings.Contains(stdout, "phone (") || !keyWorks(t, relay, key) {
		t.Fatalf("rotate-key = %d\n%s", code, stdout)
	}
	stdout, _ = captureOutput(t, func() { code = runRotateKey([]string{"--revoke-devices"}) })
	if code != 0 || !strings.Contains(stdout, "Revoked 1 paired device(s).") || keyWorks(t, relay, key) {
		t.Fatalf("rotate-key --revoke-devices = %d\n%s", code, stdout)
	}
}

// The QR holds a plain string with the relay and the code, never a key.
func TestPairPayload(t *testing.T) {
	got := pairPayload("https://relay.example.com", "ABCDE-FGHJK")
	if got != "repowire-pair:v1?relay=https%3A%2F%2Frelay.example.com&code=ABCDE-FGHJK" {
		t.Fatalf("payload = %q", got)
	}
	var buf bytes.Buffer
	printQR(&buf, got)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) < 20 || !strings.HasPrefix(lines[0], "\x1b[38;5;16;48;5;231m") || !strings.HasSuffix(lines[0], "\x1b[0m") {
		t.Fatalf("QR = %d lines, first %q", len(lines), lines[0])
	}
}
