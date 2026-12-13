package relayserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
)

// framesGolden is relay-native's pinned copy of frames as this relay writes
// them to a daemon, byte for byte, so the native Tenant's match (relay-native
// test/tunnel.test.ts). A request id, random on both relays, is written as
// REQ. Regenerate with REPOWIRE_UPDATE_GOLDEN=1.
const framesGolden = "../../relay-native/test/fixtures/frames.golden.json"

type frameCase struct {
	Name string `json:"name"`
	Raw  string `json:"raw"`
}

func TestFramesGolden(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-frames-golden-key"
	conn, _, err := dialMachine(t, server.URL, key, "desk", "i1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	waitForDaemon(t, server.URL, key, "desk")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	read := func() string {
		t.Helper()
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	var cases []frameCase

	if err := wsjson.Write(ctx, conn, map[string]any{"type": "machine_hello", "backends": []string{"claude-code"}, "capabilities": map[string]any{"inbox": true}}); err != nil {
		t.Fatal(err)
	}
	cases = append(cases, frameCase{Name: "machine_hello_ack, home elected", Raw: read()})

	// A client request whose headers arrive out of order, with a body.
	done := make(chan string, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/peers?b=2", strings.NewReader("hi"))
		req.Header.Set("X-API-Key", key)
		req.Header.Set("X-Zeta", "z")
		req.Header.Set("Accept", "a")
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		req.Header.Set("User-Agent", "golden")
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done <- ""
	}()
	raw := read()
	var request map[string]any
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatal(err)
	}
	id, _ := request["request_id"].(string)
	cases = append(cases, frameCase{Name: "http_request with a body and unordered headers", Raw: strings.Replace(raw, id, "REQ", 1)})
	if err := wsjson.Write(ctx, conn, map[string]any{"type": "http_response", "request_id": id, "status": 200, "body": base64.StdEncoding.EncodeToString(nil)}); err != nil {
		t.Fatal(err)
	}
	<-done

	if os.Getenv("REPOWIRE_UPDATE_GOLDEN") == "1" {
		out, _ := json.MarshalIndent(cases, "", "  ")
		if err := os.WriteFile(framesGolden, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := os.ReadFile(framesGolden)
	if err != nil {
		t.Fatalf("%v; regenerate with REPOWIRE_UPDATE_GOLDEN=1", err)
	}
	var want []frameCase
	if err := json.Unmarshal(stored, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cases, want) {
		t.Fatalf("%s is stale: regenerate with REPOWIRE_UPDATE_GOLDEN=1\ngot:  %+v\nwant: %+v", framesGolden, cases, want)
	}
}
