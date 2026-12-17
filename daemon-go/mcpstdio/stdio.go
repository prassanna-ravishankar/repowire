package mcpstdio

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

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
	client := &http.Client{}
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		env := readEnvelope(line)
		threadID, _ := env.Params.Meta["threadId"].(string)
		identity, proof, problem := resolveIdentity(threadID)
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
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
			writer.fail(line, err.Error())
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
		resp.Body.Close()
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
		// The daemon serves no open streams (it refuses subscriptions/
		// listen), but an answer can still come framed as an event stream:
		// each whole event is one message.
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			for _, msg := range sseMessages(body) {
				writer.line(msg)
			}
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
	Method string `json:"method"`
	Params struct {
		Meta map[string]any `json:"_meta"`
		Name string         `json:"name"`
		URI  string         `json:"uri"`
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

// output is the runtime's stdout: one message a line.
type output struct{ w *bufio.Writer }

func (o *output) line(msg []byte) {
	msg = bytes.TrimSpace(msg)
	if len(msg) == 0 {
		return
	}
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

// sseMessages are an event-stream body's messages: each event that reached
// its blank line, its data lines joined, as one compact JSON line. An event
// the body's end cut off, or one that is not JSON, is dropped.
func sseMessages(body []byte) [][]byte {
	var out [][]byte
	var data [][]byte
	for _, line := range bytes.Split(body, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		switch {
		case len(line) == 0:
			var msg bytes.Buffer
			if len(data) > 0 && json.Compact(&msg, bytes.Join(data, []byte("\n"))) == nil {
				out = append(out, msg.Bytes())
			}
			data = nil
		case bytes.HasPrefix(line, []byte("data:")):
			data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" ")))
		}
	}
	return out
}
