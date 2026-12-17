package mcpstdio

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRunRefreshesIdentityForEveryRequest(t *testing.T) {
	var proofs, peers, problems, marks []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proofs = append(proofs, r.Header.Get("X-Repowire-Identity-Proof"))
		peers = append(peers, r.Header.Get("X-Repowire-Peer"))
		problems = append(problems, r.Header.Get("X-Repowire-Identity-Problem"))
		marks = append(marks, r.Header.Get(ProxyHeader))
		fmt.Fprintln(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer server.Close()

	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_CONFIG", t.TempDir()+"/missing.yaml")
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))

	original := resolveIdentity
	t.Cleanup(func() { resolveIdentity = original })
	calls := 0
	var threadIDs []string
	resolveIdentity = func(threadID string) (string, string, string) {
		calls++
		threadIDs = append(threadIDs, threadID)
		switch calls {
		case 3:
			return "unregistered-folder", "", "" // no mesh identity resolved
		case 4:
			return "repow-test", "", "expired" // identity whose proof failed
		}
		return "repow-test", fmt.Sprintf("proof-%d", calls), ""
	}

	var out bytes.Buffer
	if code := run(strings.NewReader("{}\n{\"params\":{\"_meta\":{\"threadId\":\"thread-live\"}}}\n{}\n{}\n"), &out); code != 0 {
		t.Fatalf("run returned %d", code)
	}
	if got := strings.Join(proofs, ","); got != "proof-1,proof-2,," {
		t.Fatalf("proofs = %q", got)
	}
	// A failed proof is reported, so the daemon fails the call loudly.
	if got := strings.Join(problems, ","); got != ",,,expired" {
		t.Fatalf("problems = %q", got)
	}
	// Without a proof the shim sends no identity claim: the caller is
	// explicitly anonymous rather than an unproven claim the daemon drops.
	if got := strings.Join(peers, ","); got != "repow-test,repow-test,,repow-test" {
		t.Fatalf("peer headers = %q", got)
	}
	// Every request says it is the proxy's (the daemon's stale-tool answer
	// relies on it).
	if got := strings.Join(marks, ","); got != "1,1,1,1" {
		t.Fatalf("proxy marks = %q", got)
	}
	if got := strings.Join(threadIDs, ","); got != ",thread-live,," {
		t.Fatalf("thread ids = %q", got)
	}
}

// A line that names its protocol version in _meta gets the headers
// Streamable HTTP requires from 2026-07-28; one that does not gets none.
func TestALineNamingItsVersionGetsTheTransportHeaders(t *testing.T) {
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	for line, want := range map[string]string{
		`{"method":"tools/call","params":{` + meta + `,"name":"send"}}`:                  "2026-07-28 tools/call send",
		`{"method":"prompts/get","params":{` + meta + `,"name":"p"}}`:                    "2026-07-28 prompts/get p",
		`{"method":"resources/read","params":{` + meta + `,"uri":"skill://x/SKILL.md"}}`: "2026-07-28 resources/read skill://x/SKILL.md",
		`{"method":"skills/list","params":{` + meta + `}}`:                               "2026-07-28 skills/list ",
		`{"method":"tools/call","params":{"name":"send"}}`:                               "  ",
		`not json`: "  ",
	} {
		h := HTTPHeaders([]byte(line))
		if got := h["Mcp-Protocol-Version"] + " " + h["Mcp-Method"] + " " + h["Mcp-Name"]; got != want {
			t.Errorf("%s: headers %q, want %q", line, got, want)
		}
	}
}

// A JSON-RPC answer is passed on whatever its HTTP status, so a 2026-07-28
// error keeps its code; a status with no answer becomes the proxy's error.
func TestAnErrorAnswerKeepsItsCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), `"id":8`):
			http.Error(w, "plain failure", http.StatusBadGateway)
			return
		case strings.Contains(string(body), `"id":9`): // JSON, but no JSON-RPC answer
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintln(w, `{"detail":"unauthorized"}`)
			return
		case r.Header.Get("Mcp-Method") != "skills/get": // the proxy sent its headers
			http.Error(w, "no Mcp-Method", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintln(w, `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"unknown skill"}}`)
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_CONFIG", t.TempDir()+"/missing.yaml")
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))
	original := resolveIdentity
	t.Cleanup(func() { resolveIdentity = original })
	resolveIdentity = func(string) (string, string, string) { return "", "", "" }

	var out bytes.Buffer
	in := `{"jsonrpc":"2.0","id":7,"method":"skills/get","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"},"uri":"skill://nope/SKILL.md"}}` + "\n" +
		`{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{}}` + "\n"
	if code := run(strings.NewReader(in), &out); code != 0 {
		t.Fatalf("run returned %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || lines[0] != `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"unknown skill"}}` ||
		!strings.Contains(lines[1], `"id":8`) || !strings.Contains(lines[1], `-32000`) || !strings.Contains(lines[1], "HTTP 502") ||
		!strings.Contains(lines[2], `"id":9`) || !strings.Contains(lines[2], `-32000`) || !strings.Contains(lines[2], "HTTP 401") {
		t.Fatalf("out = %q", out.String())
	}
}

// An answer over the limit is refused with an error, never passed on cut short.
func TestAnAnswerOverTheLimitIsRefusedNotCut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"text":%q}}`, strings.Repeat("x", 200))
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_CONFIG", t.TempDir()+"/missing.yaml")
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))
	original, limit := resolveIdentity, maxResponse
	t.Cleanup(func() { resolveIdentity, maxResponse = original, limit })
	resolveIdentity = func(string) (string, string, string) { return "", "", "" }

	for _, tc := range []struct {
		limit int64
		cut   bool
	}{{100, true}, {1000, false}} {
		maxResponse = tc.limit
		var out bytes.Buffer
		if code := run(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out); code != 0 {
			t.Fatalf("run returned %d", code)
		}
		got := strings.TrimSpace(out.String())
		if tc.cut && (!strings.Contains(got, "-32000") || !strings.Contains(got, "over 100 bytes")) {
			t.Errorf("over the limit: %q, want the proxy's error", got)
		}
		if !tc.cut && !strings.Contains(got, strings.Repeat("x", 200)) {
			t.Errorf("under the limit: %q, want the answer whole", got)
		}
	}
}

// A subscriptions/listen answer is an event stream that stays open: the
// proxy passes on its events as they come and goes on answering the next
// lines. A client's cancel closes it quietly; a stream that ends with no
// answer (the daemon gone) gets the proxy's error, so the client can listen
// again.
func TestAnOpenEventStreamDoesNotHoldUpTheNextRequests(t *testing.T) {
	closed := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.ID) == 0 { // a notification: accepted, no body
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if req.Method != "subscriptions/listen" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"skills":[]}}`, req.ID)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/subscriptions/acknowledged\",\"params\":{\"for\":%s}}\n\n", req.ID)
		w.(http.Flusher).Flush()
		var sid string
		_ = json.Unmarshal(req.ID, &sid)
		if sid == "esc" { // asked as "\u0065sc", answered as "esc": one id
			fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"esc\",\"result\":{}}\n\n")
			return
		}
		if sid == "split" { // one event over two data lines, then one cut off
			fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\ndata: \"method\":\"notifications/x\",\"params\":{\"for\":\"split\"}}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"split\",\"res")
			return
		}
		if string(req.ID) == `"answers"` { // the stream's own answer ends it
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{}}\n\n", req.ID)
			return
		}
		if string(req.ID) == `"drops"` {
			closed <- "dropped"
			return // the daemon went away mid-stream
		}
		<-r.Context().Done()
		closed <- "cancelled"
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_CONFIG", t.TempDir()+"/missing.yaml")
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))
	original := resolveIdentity
	t.Cleanup(func() { resolveIdentity = original })
	resolveIdentity = func(string) (string, string, string) { return "", "", "" }

	stdin, feed := io.Pipe()
	stdout, sink := io.Pipe()
	done := make(chan int)
	go func() { done <- run(stdin, sink); sink.Close() }()
	// stdout is drained as it is written, as a runtime's stdio pipe is
	// buffered: the proxy is never held up by a slow reader here.
	out := make(chan string, 64)
	go func() {
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			out <- lines.Text()
		}
		close(out)
	}()
	next := func() string {
		t.Helper()
		select {
		case l := <-out:
			return l
		case <-time.After(5 * time.Second):
			t.Fatal("no line from the proxy: it is held up")
			return ""
		}
	}
	send := func(s string) { fmt.Fprintln(feed, s) }

	send(`{"jsonrpc":"2.0","id":"sub","method":"subscriptions/listen","params":{}}`)
	if l := next(); !strings.Contains(l, "acknowledged") || !strings.Contains(l, `"for":"sub"`) {
		t.Fatalf("ack = %q", l)
	}
	send(`{"jsonrpc":"2.0","id":2,"method":"skills/list","params":{}}`)
	if l := next(); !strings.Contains(l, `"id":2`) || !strings.Contains(l, "skills") {
		t.Fatalf("a request after the stream = %q", l)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"sub"}}`)
	select {
	case how := <-closed:
		if how != "cancelled" {
			t.Fatalf("stream ended %s", how)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the client's cancel did not close the stream")
	}
	// A stream that ends with its answer gets no error after it (one would
	// arrive before the next stream's, a round trip later).
	send(`{"jsonrpc":"2.0","id":"answers","method":"subscriptions/listen","params":{}}`)
	if l := next(); !strings.Contains(l, "acknowledged") {
		t.Fatalf("ack = %q", l)
	}
	if l := next(); !strings.Contains(l, `"id":"answers","result"`) {
		t.Fatalf("answer = %q", l)
	}
	send(`{"jsonrpc":"2.0","id":"drops","method":"subscriptions/listen","params":{}}`)
	var got []string
	for len(got) < 2 {
		l := next()
		if strings.Contains(l, `"answers"`) {
			t.Fatalf("after its answer: %q", l)
		}
		if strings.Contains(l, `"drops"`) {
			got = append(got, l)
		}
	}
	if !strings.Contains(got[0], "acknowledged") || !strings.Contains(got[1], "-32000") || !strings.Contains(got[1], "without an answer") {
		t.Fatalf("a dropped stream = %q", got)
	}
	// An id is matched by value: its answer ends the stream with no error
	// (one would arrive before the next stream's).
	send(`{"jsonrpc":"2.0","id":"\u0065sc","method":"subscriptions/listen","params":{}}`)
	if l := next(); !strings.Contains(l, "acknowledged") {
		t.Fatalf("ack = %q", l)
	}
	if l := next(); l != `{"jsonrpc":"2.0","id":"esc","result":{}}` {
		t.Fatalf("answer = %q", l)
	}
	// An event's data lines make one message on one line; an event the
	// stream's end cuts off is dropped, and the stream gets the proxy's error.
	send(`{"jsonrpc":"2.0","id":"split","method":"subscriptions/listen","params":{}}`)
	if l := next(); strings.Contains(l, `"esc"`) || !strings.Contains(l, "acknowledged") {
		t.Fatalf("ack = %q", l)
	}
	if l := next(); l != `{"jsonrpc":"2.0","method":"notifications/x","params":{"for":"split"}}` {
		t.Fatalf("a two-line event = %q", l)
	}
	if l := next(); !strings.Contains(l, `"id":"split"`) || !strings.Contains(l, "-32000") {
		t.Fatalf("after a cut-off event = %q", l)
	}
	feed.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("run = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not end with stdin")
	}
	// The cancelled stream wrote nothing after its cancel.
	for l := range out {
		if strings.Contains(l, `"sub"`) || strings.Contains(l, `"answers"`) || strings.Contains(l, `"esc"`) || strings.Contains(l, "split") {
			t.Fatalf("after its cancel: %q", l)
		}
	}
}
