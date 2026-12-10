package acp

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// TestMain doubles as the fake agent's process: re-executed with
// ACP_FAKE_AGENT set, the test binary speaks ACP on its stdio.
func TestMain(m *testing.M) {
	switch os.Getenv("ACP_FAKE_AGENT") {
	case "":
		os.Exit(m.Run())
	case "graceful-child":
		// A tool that shuts down cleanly on SIGTERM, saying so.
		child := exec.Command("sh", "-c", `trap 'echo bye >&2; exit 0' TERM; echo "child=$$" >&2; while :; do sleep 0.1; done`)
		child.Stderr = os.Stderr
		_ = child.Start()
	case "with-child":
		// A grandchild in the agent's process group, as an agent's tool would
		// be, and one that ignores SIGTERM: only killing the group ends it.
		// It reports its pid only once its trap is set.
		child := exec.Command("sh", "-c", `trap "" TERM; echo "child=$$" >&2; exec sleep 300`)
		child.Stderr = os.Stderr
		_ = child.Start()
	}
	fakeAgent(os.Stdin, os.Stdout)
	os.Exit(0)
}

// fakeAgent is a small ACP agent:
//   - session/new answers auth_required in a cwd named "/needs-auth";
//   - session/load replays one agent_message_chunk, then answers;
//   - a prompt streams its text back as two chunks and ends end_turn;
//   - a prompt "permission" asks once and echoes the outcome it got;
//   - a prompt "hang" waits for session/cancel and ends cancelled;
//   - a prompt "fs" asks the client to read a file and echoes the error code.
func fakeAgent(r io.Reader, w io.Writer) {
	var mu sync.Mutex
	send := func(v map[string]any) {
		v["jsonrpc"] = "2.0"
		line, _ := json.Marshal(v)
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write(append(line, '\n'))
	}
	_, _ = io.WriteString(w, "fake agent log line, not JSON\n")
	cancelled := make(chan struct{}, 1)
	answers := map[string]chan json.RawMessage{}
	var answersMu sync.Mutex
	ask := func(id, method string, params map[string]any) json.RawMessage {
		ch := make(chan json.RawMessage, 1)
		answersMu.Lock()
		answers[id] = ch
		answersMu.Unlock()
		send(map[string]any{"id": id, "method": method, "params": params})
		return <-ch
	}
	chunk := func(session, text string) {
		send(map[string]any{"method": "session/update", "params": map[string]any{
			"sessionId": session, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}},
		}})
	}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		if m.Method == "" { // an answer to one of our requests
			var id string
			_ = json.Unmarshal(m.ID, &id)
			answersMu.Lock()
			ch := answers[id]
			answersMu.Unlock()
			if ch != nil {
				if len(m.Error) > 0 {
					ch <- m.Error
				} else {
					ch <- m.Result
				}
			}
			continue
		}
		id := m.ID
		session, _ := m.Params["sessionId"].(string)
		switch m.Method {
		case "initialize":
			send(map[string]any{"id": id, "result": map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": true}, "authMethods": []any{map[string]any{"id": "oauth", "name": "Sign in"}}}})
		case "session/new":
			if m.Params["cwd"] == "/needs-auth" {
				send(map[string]any{"id": id, "error": map[string]any{"code": -32000, "message": "Authentication required"}})
				continue
			}
			servers, _ := json.Marshal(m.Params["mcpServers"])
			send(map[string]any{"id": id, "result": map[string]any{"sessionId": "s-" + string(servers)}})
		case "session/load":
			chunk(session, "history")
			send(map[string]any{"id": id, "result": map[string]any{}})
		case "session/close":
			send(map[string]any{"id": id, "result": map[string]any{}})
		case "session/cancel":
			cancelled <- struct{}{}
		case "session/prompt":
			prompt, _ := m.Params["prompt"].([]any)
			text, _ := prompt[0].(map[string]any)["text"].(string)
			go func(id json.RawMessage, session, text string) {
				switch text {
				case "permission":
					got := ask("perm-"+session, "session/request_permission", map[string]any{
						"sessionId": session, "toolCall": map[string]any{"toolCallId": "t1", "title": "Run tests", "kind": "execute"},
						"options": []any{map[string]any{"optionId": "yes", "name": "Allow", "kind": "allow_once"}, map[string]any{"optionId": "no", "name": "Reject", "kind": "reject_once"}},
					})
					chunk(session, string(got))
				case "hang":
					<-cancelled
					send(map[string]any{"id": id, "result": map[string]any{"stopReason": "cancelled"}})
					return
				case "fs":
					chunk(session, string(ask("fs-1", "fs/read_text_file", map[string]any{"sessionId": session, "path": "/etc/hosts"})))
				default:
					half := len(text) / 2
					chunk(session, text[:half])
					chunk(session, text[half:])
				}
				send(map[string]any{"id": id, "result": map[string]any{"stopReason": "end_turn"}})
			}(id, session, text)
		default:
			if len(id) > 0 {
				send(map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "unknown " + m.Method}})
			}
		}
	}
}

// pipedClient connects a Client to an in-process fake agent.
func pipedClient(t *testing.T, h Handler) *Client {
	t.Helper()
	agentIn, clientOut := io.Pipe()
	clientIn, agentOut := io.Pipe()
	go func() {
		fakeAgent(agentIn, agentOut)
		_ = agentOut.Close()
	}()
	t.Cleanup(func() { _ = clientOut.Close(); _ = agentIn.Close() })
	return NewClient(clientIn, clientOut, h)
}

// transcript collects updates safely.
type transcript struct {
	mu    sync.Mutex
	parts []string
}

func (tr *transcript) add(u Update) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.parts = append(tr.parts, u.SessionID+":"+u.Kind+":"+u.Text)
}

func (tr *transcript) String() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return strings.Join(tr.parts, "|")
}
