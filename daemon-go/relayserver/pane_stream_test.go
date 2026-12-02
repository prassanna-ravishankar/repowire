package relayserver

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket/wsjson"
)

// TestPaneStreamTunnelsToTheOwner (#665): the owner's pane stream reaches the
// daemon's pane route for that peer and streams its frames back; a refusal
// keeps its JSON type; without the owner's cookie there is no stream.
func TestPaneStreamTunnelsToTheOwner(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-pane-key"
	conn := connectDaemon(t, server.URL, key)

	paths := make(chan string, 2)
	go func() {
		for i := 0; i < 2; i++ {
			var request map[string]any
			for request["type"] != "http_stream_request" { // skip anything else the relay sends first
				request = nil
				if wsjson.Read(context.Background(), conn, &request) != nil {
					return
				}
			}
			paths <- request["path"].(string)
			id := request["request_id"]
			if i == 0 {
				_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_start", "request_id": id, "status": 200, "headers": map[string]string{"Content-Type": "text/event-stream"}})
				_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_chunk", "request_id": id, "body": base64.StdEncoding.EncodeToString([]byte("data: {\"pane_id\":\"%1\"}\n\n"))})
			} else {
				_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_start", "request_id": id, "status": 409, "headers": map[string]string{"Content-Type": "application/json"}})
				_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_chunk", "request_id": id, "body": base64.StdEncoding.EncodeToString([]byte(`{"error":"agent_not_in_pane","hint":"h"}`))})
			}
			_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_end", "request_id": id})
		}
	}()

	resp, err := http.DefaultClient.Do(cookieRequest(t, http.MethodGet, server.URL+"/peers/repow-1-w%20x/pane/stream", key, nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := <-paths; got != "/peers/repow-1-w%20x/pane/stream" {
		t.Fatalf("daemon path = %q", got)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || !strings.Contains(string(body), `"pane_id"`) {
		t.Fatalf("stream = %d %s %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}

	resp, err = http.DefaultClient.Do(cookieRequest(t, http.MethodGet, server.URL+"/peers/w/pane/stream", key, nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	<-paths
	if resp.StatusCode != http.StatusConflict || resp.Header.Get("Content-Type") != "application/json" || !strings.Contains(string(body), "agent_not_in_pane") {
		t.Fatalf("refusal = %d %s %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}

	for _, dots := range []string{"%2E", "%2E%2E"} {
		resp, err := http.DefaultClient.Do(cookieRequest(t, http.MethodGet, server.URL+"/peers/"+dots+"/pane/stream", key, nil))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("peer %s = %d, want 404 before reaching the daemon", dots, resp.StatusCode)
		}
	}

	resp, err = http.Get(server.URL + "/peers/w/pane/stream")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without the owner's cookie = %d", resp.StatusCode)
	}
}

// TestAShareLinkHasNoPaneStream: a share's routes reach only the event feed;
// the pane stream under /s/ is not a route (it falls to the owner tunnel,
// which a share id cannot open).
func TestAShareLinkHasNoPaneStream(t *testing.T) {
	relay := New("")
	server := httptest.NewServer(relay.Handler())
	t.Cleanup(server.Close)
	key := "rw_test-pane-share-key"
	_ = connectDaemon(t, server.URL, key)
	owner, _ := relay.tokens.validate(key)
	share, err := relay.tokens.createShare(owner.UserID, "w", "", "", "ro", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/s/" + share.ShareID + "/pane/stream", "/s/" + share.ShareID + "/peers/w/pane/stream"} {
		resp, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("%s through a share link = %d", path, resp.StatusCode)
		}
	}
}
