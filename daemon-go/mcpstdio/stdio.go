package mcpstdio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/hooks"
)

var resolveIdentity = hooks.MCPIdentityProofForThread

// ProxyHeader marks a request as the stdio proxy's: the daemon then knows
// each line of its answer reaches the runtime as one message (a stale tool's
// list_changed notification among them).
const ProxyHeader = "X-Repowire-Stdio-Proxy"

// maxResponse is the largest answer the proxy passes on: room for a 16 MiB
// skill (SEP-2640's limit) read as base64, with its JSON around it. A larger
// one is refused, never cut short.
var maxResponse int64 = 24 << 20

// Run proxies newline-delimited MCP stdio messages to the daemon's stateless
// Streamable HTTP endpoint while preserving the hosting runtime's identity.
func Run() int {
	return run(os.Stdin, os.Stdout)
}

func run(in io.Reader, out io.Writer) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "repowire mcp:", err)
		return 1
	}
	endpoint := fmt.Sprintf("http://%s:%d/mcp", cfg.Daemon.Host, cfg.Daemon.Port)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 16<<20)
	writer := &output{w: bufio.NewWriter(out)}
	streams := &openStreams{cancel: map[string]context.CancelFunc{}}
	// At the end of stdin every open stream is closed, and waited for, so
	// nothing is written after run returns.
	defer streams.closeAll()
	client := &http.Client{}
	for scanner.Scan() {
		line := bytes.Clone(bytes.TrimSpace(scanner.Bytes()))
		if len(line) == 0 {
			continue
		}
		env := readEnvelope(line)
		if env.Method == "notifications/cancelled" {
			streams.close(env.Params.RequestID) // and the daemon is told too
		}
		threadID, _ := env.Params.Meta["threadId"].(string)
		identity, proof, problem := resolveIdentity(threadID)
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
			cancel()
			writer.fail(line, err.Error())
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set(ProxyHeader, "1")
		for k, v := range env.httpHeaders() {
			req.Header.Set(k, v)
		}
		// A proven claim, a claim whose proof failed (the daemon then fails
		// the call loudly), or nothing: a runtime without a mesh identity is
		// anonymous mcp-http by design, not an unproven claim the daemon drops.
		switch {
		case proof != "":
			req.Header.Set("X-Repowire-Peer", identity)
			req.Header.Set("X-Repowire-Identity-Proof", proof)
		case problem != "":
			req.Header.Set("X-Repowire-Peer", identity)
			req.Header.Set("X-Repowire-Identity-Problem", problem)
		}
		if cfg.Daemon.AuthToken != "" {
			req.Header.Set("Authorization", "Bearer "+cfg.Daemon.AuthToken)
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			writer.fail(line, err.Error())
			continue
		}
		// An event stream (a 2026-07-28 subscriptions/listen) stays open:
		// it is passed on as its events arrive, while the next lines are
		// read.
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			streams.open(env.ID, cancel, func(ctx context.Context) { stream(ctx, resp.Body, line, env.ID, writer) })
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
		resp.Body.Close()
		cancel()
		if err == nil && int64(len(body)) > maxResponse {
			err = fmt.Errorf("the response is over %d bytes", maxResponse)
		}
		if err != nil {
			writer.fail(line, err.Error())
			continue
		}
		// From 2026-07-28 a JSON-RPC error comes with a 4xx status: it is
		// the server's answer, passed on as it is, so its code reaches the
		// client. Only a status with no JSON-RPC answer becomes the proxy's.
		if (resp.StatusCode < 200 || resp.StatusCode >= 300) && !isRPCResponse(body) {
			writer.fail(line, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(body)))
			continue
		}
		writer.line(body)
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "repowire mcp:", err)
		return 1
	}
	return 0
}

// isRPCResponse reports whether body is a JSON-RPC response: a result or an
// error.
func isRPCResponse(body []byte) bool {
	var r struct {
		JSONRPC string          `json:"jsonrpc"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	return json.Unmarshal(bytes.TrimSpace(body), &r) == nil && r.JSONRPC == "2.0" && (r.Result != nil || r.Error != nil)
}

// envelope is what the proxy reads of a request line: the thread it runs in,
// and what the 2026-07-28 HTTP transport repeats in headers.
type envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Meta      map[string]any  `json:"_meta"`
		Name      string          `json:"name"`
		URI       string          `json:"uri"`
		RequestID json.RawMessage `json:"requestId"` // notifications/cancelled
	} `json:"params"`
}

// HTTPHeaders are the transport headers the proxy sends with a request line
// (httpHeaders).
func HTTPHeaders(line []byte) map[string]string { return readEnvelope(line).httpHeaders() }

func readEnvelope(line []byte) envelope {
	var env envelope
	_ = json.Unmarshal(line, &env)
	return env
}

// httpHeaders are the headers Streamable HTTP requires of a request that
// names its protocol version in _meta (2026-07-28 and later): the version,
// the method, and for a tool, prompt or resource its name. stdio has no
// headers, so the proxy, which turns each line into an HTTP request, adds
// them. A request without a version in _meta (an initialize-era client)
// gets none, as before.
func (e envelope) httpHeaders() map[string]string {
	version, _ := e.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string)
	if version == "" || e.Method == "" {
		return nil
	}
	headers := map[string]string{"Mcp-Protocol-Version": version, "Mcp-Method": e.Method}
	switch e.Method {
	case "tools/call", "prompts/get":
		headers["Mcp-Name"] = e.Params.Name
	case "resources/read":
		headers["Mcp-Name"] = e.Params.URI
	}
	return headers
}

// output is the runtime's stdout: one message a line, whole, whichever
// request or stream writes it.
type output struct {
	mu sync.Mutex
	w  *bufio.Writer
}

func (o *output) line(msg []byte) {
	msg = bytes.TrimSpace(msg)
	if len(msg) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.w.Write(msg)      //nolint:errcheck
	o.w.WriteByte('\n') //nolint:errcheck
	o.w.Flush()
}

// fail answers request with the proxy's error; a notification gets none.
func (o *output) fail(request []byte, message string) {
	var envelope struct {
		ID any `json:"id"`
	}
	_ = json.Unmarshal(request, &envelope)
	if envelope.ID == nil {
		return
	}
	raw, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": envelope.ID,
		"error": map[string]any{"code": -32000, "message": message},
	})
	o.line(raw)
}

// openStreams are the event streams being passed on, by request id, so a
// client's notifications/cancelled can close one.
type openStreams struct {
	mu     sync.Mutex
	cancel map[string]context.CancelFunc
	wg     sync.WaitGroup
}

// idKey is a request id by value: "\u0041" and "A" are one id, the string
// "1" and the number 1 are two.
func idKey(id json.RawMessage) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(id))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return string(id)
	}
	switch v := v.(type) {
	case string:
		return "s:" + v
	case json.Number:
		return "n:" + v.String()
	}
	return string(id)
}

func (s *openStreams) open(id json.RawMessage, cancel context.CancelFunc, run func(context.Context)) {
	ctx, stop := context.WithCancel(context.Background())
	key := idKey(id)
	s.mu.Lock()
	s.cancel[key] = func() { stop(); cancel() }
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.close(id)
		run(ctx)
	}()
}

func (s *openStreams) close(id json.RawMessage) {
	if len(id) == 0 {
		return
	}
	key := idKey(id)
	s.mu.Lock()
	cancel := s.cancel[key]
	delete(s.cancel, key)
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *openStreams) closeAll() {
	s.mu.Lock()
	for key, cancel := range s.cancel {
		cancel()
		delete(s.cancel, key)
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// stream passes an event stream's messages on as they arrive. A stream that
// ends with no answer to its request, unless the client closed it, gets the
// proxy's error, so the client knows to listen again (after a daemon
// restart, say).
func stream(ctx context.Context, body io.ReadCloser, request []byte, id json.RawMessage, writer *output) {
	stop := context.AfterFunc(ctx, func() { body.Close() })
	defer stop()
	defer body.Close()
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), int(maxResponse))
	var data [][]byte
	answered := false
	// An event is dispatched at its blank line, its data lines joined, and
	// passed on as one compact line; one cut off by the stream's end is
	// dropped, never written half.
	flush := func() {
		if len(data) == 0 {
			return
		}
		var msg bytes.Buffer
		err := json.Compact(&msg, bytes.Join(data, []byte("\n")))
		data = nil
		if err != nil {
			return // not a JSON-RPC message
		}
		if isRPCResponse(msg.Bytes()) && idKey(responseID(msg.Bytes())) == idKey(id) {
			answered = true
		}
		writer.line(msg.Bytes())
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		switch {
		case len(line) == 0:
			flush()
		case bytes.HasPrefix(line, []byte("data:")):
			data = append(data, bytes.Clone(bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))))
		}
	}
	// The stream's end without a blank line cuts its last event off.
	if answered || ctx.Err() != nil {
		return
	}
	reason := "the event stream ended without an answer"
	if err := scanner.Err(); err != nil {
		reason += ": " + err.Error()
	}
	writer.fail(request, reason)
}

func responseID(msg []byte) json.RawMessage {
	var r struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(msg, &r)
	return r.ID
}
