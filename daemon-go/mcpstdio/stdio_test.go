package mcpstdio

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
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

// An answer framed as an event stream is passed on one message a line: an
// event's data lines make one compact message, and an event the body's end
// cut off is dropped, never written half.
func TestAnEventStreamAnswerIsOneMessageAnEvent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\n"+
			"data:  \"method\":\"notifications/x\"}\n\n"+
			"event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\r\n\r\n"+
			"data: not json\n\n"+
			"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"res")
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
	if code := run(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out); code != 0 {
		t.Fatalf("run returned %d", code)
	}
	want := `{"jsonrpc":"2.0","method":"notifications/x"}` + "\n" + `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n"
	if out.String() != want {
		t.Fatalf("out = %q, want %q", out.String(), want)
	}
}
