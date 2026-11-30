package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// newStreamRig builds a hub with a real registry and an httptest server serving
// ONLY the SSE stream route, so the test is independent of the other HTTP
// groups' wiring. Auth is disabled (empty token via newTestHub).
func newStreamRig(t *testing.T) (*Hub, *httptest.Server) {
	t.Helper()
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.EventsStreamRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return h, srv
}

// readDataFrame reads SSE lines until it sees a `data: ` frame, returning its
// payload, or fails on timeout/EOF. Keepalive comment frames (`: ...`) and blank
// separators are skipped.
func readDataFrame(t *testing.T, sc *bufio.Scanner) string {
	t.Helper()
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") {
			return strings.TrimPrefix(line, "data: ")
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scanning SSE stream: %v", err)
	}
	t.Fatal("stream closed before a data frame arrived")
	return ""
}

// TestEventsStreamFlushesThenStreamsLive is the primary path: a pre-existing
// event is delivered in the initial flush, then an event pushed live after the
// connection is open arrives as a second data frame. This proves subscribe +
// initial flush + wake-on-AddEvent all wire together.
func TestEventsStreamFlushesThenStreamsLive(t *testing.T) {
	h, srv := newStreamRig(t)

	// Buffer one event before connecting — it must appear in the initial flush.
	h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer": "a", "text": "first"})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events/stream", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /events/stream: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", cc)
	}
	if xb := resp.Header.Get("X-Accel-Buffering"); xb != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", xb)
	}

	sc := bufio.NewScanner(resp.Body)

	// Initial flush: the pre-existing event.
	if got := readDataFrame(t, sc); !strings.Contains(got, `"first"`) {
		t.Fatalf("initial flush frame = %q, want it to contain %q", got, "first")
	}

	// Push a live event; the handler must wake and stream it. Small delay so the
	// handler has entered its select loop (the initial-flush drain is done).
	time.Sleep(50 * time.Millisecond)
	h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer": "b", "text": "second"})

	if got := readDataFrame(t, sc); !strings.Contains(got, `"second"`) {
		t.Fatalf("live frame = %q, want it to contain %q", got, "second")
	}
}

// TestEventsStreamRejectsNonGet asserts the handler fails loud on a wrong method
// rather than holding a connection open.
func TestEventsStreamRejectsNonGet(t *testing.T) {
	_, srv := newStreamRig(t)
	resp, err := http.Post(srv.URL+"/events/stream", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /events/stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", resp.StatusCode)
	}
}

// openStream opens /events/stream with the given query and returns a scanner
// over its body.
func openStream(t *testing.T, srv *httptest.Server, query string) *bufio.Scanner {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events/stream"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return bufio.NewScanner(resp.Body)
}

func frameID(t *testing.T, payload string) string {
	t.Helper()
	var ev map[string]any
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		t.Fatalf("frame %q: %v", payload, err)
	}
	id, _ := ev["id"].(string)
	return id
}

// TestEventsStreamResumesSince: a stream reopened with ?since=<id> replays
// only what followed that event, not the whole window, then streams live.
// An id no longer held replays the whole window, so nothing is skipped.
func TestEventsStreamResumesSince(t *testing.T) {
	h, srv := newStreamRig(t)
	for _, text := range []string{"one", "two", "three"} {
		h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer": "a", "text": text})
	}
	buffered := h.reg.GetEvents()
	ids := make([]string, len(buffered))
	for i, ev := range buffered {
		ids[i], _ = ev["id"].(string)
	}

	t.Run("after the first event", func(t *testing.T) {
		sc := openStream(t, srv, "?since="+url.QueryEscape(ids[0]))
		for _, want := range ids[1:] {
			if got := frameID(t, readDataFrame(t, sc)); got != want {
				t.Fatalf("replayed %s, want %s", got, want)
			}
		}
	})

	t.Run("from the newest event replays nothing", func(t *testing.T) {
		sc := openStream(t, srv, "?since="+url.QueryEscape(ids[len(ids)-1]))
		time.Sleep(100 * time.Millisecond) // the stream is open and has sent its first batch
		h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer": "a", "text": "live"})
		live := h.reg.GetEvents()
		want, _ := live[len(live)-1]["id"].(string)
		if got := frameID(t, readDataFrame(t, sc)); got != want {
			t.Fatalf("first frame %s, want only the live event %s", got, want)
		}
	})

	t.Run("an unknown id replays the window", func(t *testing.T) {
		sc := openStream(t, srv, "?since=evicted-long-ago")
		if got := frameID(t, readDataFrame(t, sc)); got != ids[0] {
			t.Fatalf("first frame %s, want the window from %s", got, ids[0])
		}
	})
}

// flushHookWriter is a ResponseWriter whose first Flush runs onFirstFlush,
// so a test can add an event exactly while the initial batch is flushing.
type flushHookWriter struct {
	mu           sync.Mutex
	header       http.Header
	body         strings.Builder
	flushes      int
	onFirstFlush func()
}

func (w *flushHookWriter) Header() http.Header { return w.header }
func (w *flushHookWriter) WriteHeader(int)     {}
func (w *flushHookWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.Write(p)
}
func (w *flushHookWriter) Flush() {
	w.mu.Lock()
	w.flushes++
	first := w.flushes == 1
	w.mu.Unlock()
	if first {
		w.onFirstFlush()
	}
}
func (w *flushHookWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

// TestEventsStreamDeliversAnEventAddedDuringTheFirstFlush: an event added
// after the first batch was read but while it is flushing raises the only
// wake for it, so it must still be streamed without waiting for another one.
func TestEventsStreamDeliversAnEventAddedDuringTheFirstFlush(t *testing.T) {
	h := newTestHub(t)
	h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer": "a", "text": "before"})
	newest, _ := h.reg.GetEvents()[0]["id"].(string)
	w := &flushHookWriter{header: http.Header{}}
	w.onFirstFlush = func() {
		h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer": "a", "text": "during-flush"})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/events/stream?since="+url.QueryEscape(newest), nil).WithContext(ctx)
	done := make(chan struct{})
	go func() { h.handleEventsStream(w, req); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(w.String(), "during-flush") {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("an event added during the first flush was never streamed; body=%q", w.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}
