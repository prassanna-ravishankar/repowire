package relayserver

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
)

// Exercise the real share route, tunnel and incremental SSE filter. The fake
// daemon supplies identical retained and subsequently released live batches to
// private and anonymous readers; no provider, real daemon or share is contacted.
func TestActivityShareProxyRetainedAndLive(t *testing.T) {
	for _, audience := range []string{"owner", "peer-id-share", "legacy-name-share"} {
		t.Run(audience, func(t *testing.T) {
			relay := New("")
			t.Cleanup(func() { _ = relay.Close() })
			if err := relay.EnableShareStore(filepath.Join(t.TempDir(), "shares.sqlite")); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(relay.Handler())
			t.Cleanup(server.Close)
			key := "rw_test-activity-proxy"
			conn := connectDaemon(t, server.URL, key)
			owner, ok := relay.tokens.validate(key)
			if !ok {
				t.Fatal("fake owner not registered")
			}
			path := "/events/stream"
			if audience != "owner" {
				peerID := "peer-fixture"
				if audience == "legacy-name-share" {
					peerID = ""
				}
				share, err := relay.tokens.createShare(owner.UserID, "worker-fixture", peerID, "", "ro", 0)
				if err != nil {
					t.Fatal(err)
				}
				path = "/s/" + share.ShareID + "/stream"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			releaseLive := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				var request map[string]any
				for request["type"] != "http_stream_request" {
					if err := wsjson.Read(ctx, conn, &request); err != nil {
						done <- err
						return
					}
				}
				if request["path"] != "/events/stream" {
					done <- fmt.Errorf("wrong tunnel path: %v", request)
					return
				}
				id := request["request_id"]
				send := func(typ string, fields map[string]any) error {
					fields["type"], fields["request_id"] = typ, id
					return wsjson.Write(ctx, conn, fields)
				}
				if err := send("http_stream_start", map[string]any{"status": 200, "headers": map[string]string{"Content-Type": "text/event-stream"}}); err != nil {
					done <- err
					return
				}
				for _, batch := range []string{"retained", "live"} {
					if batch == "live" {
						select {
						case <-releaseLive:
						case <-ctx.Done():
							done <- ctx.Err()
							return
						}
					}
					var chunk strings.Builder
					for _, phase := range []string{"started", "completed", "conflict"} {
						event := map[string]any{"id": batch + "-" + phase, "type": "runtime_activity", "peer_id": "peer-fixture", "peer": "worker-fixture", "subject_id": batch + "-subject", "version": 1, "family": "tool", "kind": "command", "coverage": "partial", "freshness": "last_observed"}
						if phase == "conflict" {
							event["conflict_phase"] = "completed"
							event["state"] = map[string]any{"lifecycle": "unknown", "outcome": "unknown", "conflict": true}
						} else {
							event["observation"] = map[string]any{"phase": phase, "command": "PRIVATE_COMMAND_" + batch, "output": "PRIVATE_OUTPUT_" + batch}
						}
						data, err := json.Marshal(event)
						if err != nil {
							done <- err
							return
						}
						fmt.Fprintf(&chunk, "data: %s\n\n", data)
					}
					fmt.Fprintf(&chunk, "data: {\"id\":\"%s-public\",\"type\":\"chat_turn\",\"peer_id\":\"peer-fixture\",\"peer\":\"worker-fixture\"}\n\n", batch)
					// Split inside a JSON frame to exercise buffering, not just whole chunks.
					body := chunk.String()
					for _, part := range []string{body[:19], body[19:]} {
						if err := send("http_stream_chunk", map[string]any{"body": base64.StdEncoding.EncodeToString([]byte(part))}); err != nil {
							done <- err
							return
						}
					}
				}
				done <- send("http_stream_end", map[string]any{})
			}()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if audience == "owner" {
				req.AddCookie(&http.Cookie{Name: "rw_token", Value: key})
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d", resp.StatusCode)
			}
			scanner := bufio.NewScanner(resp.Body)
			var body strings.Builder
			released := false
			for scanner.Scan() {
				line := scanner.Text()
				body.WriteString(line)
				body.WriteByte('\n')
				if strings.Contains(line, `"id":"retained-public"`) && !released {
					close(releaseLive)
					released = true
				}
			}
			if err := scanner.Err(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			for _, batch := range []string{"retained", "live"} {
				if !strings.Contains(body.String(), batch+"-public") {
					t.Fatalf("missing %s public control", batch)
				}
				for _, value := range []string{batch + "-started", batch + "-completed", batch + "-conflict", "PRIVATE_COMMAND_" + batch, "PRIVATE_OUTPUT_" + batch} {
					present := strings.Contains(body.String(), value)
					if present != (audience == "owner") {
						t.Fatalf("%s presence=%t for %s", value, present, audience)
					}
				}
			}
		})
	}
}
