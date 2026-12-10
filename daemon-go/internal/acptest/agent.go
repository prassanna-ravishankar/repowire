// Package acptest is a fake ACP agent for tests: in process on pipes, or as
// a child process of the test binary itself.
package acptest

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// Env names the fake agent mode a re-executed test binary runs.
const Env = "ACP_FAKE_AGENT"

// RunIfAgent, first in a TestMain, makes the test binary the fake agent when
// it was started as one (Env set), and never returns then. Modes: "plain";
// "with-child", a grandchild that ignores SIGTERM; "graceful-child", one
// that exits on it, saying so on stderr.
func RunIfAgent() {
	switch os.Getenv(Env) {
	case "":
		return
	case "graceful-child":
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
	Agent(os.Stdin, os.Stdout)
	os.Exit(0)
}

// Agent is a small ACP agent on r and w:
//   - session/new answers auth_required in a cwd ending "/needs-auth";
//   - session/load replays one agent_message_chunk, then answers;
//   - a prompt streams its text back as two chunks and ends end_turn;
//   - a prompt "permission" asks once and echoes the outcome it got;
//   - a prompt "hang" waits for session/cancel and ends cancelled;
//   - a prompt "fs" asks the client to read a file and echoes the error code;
//   - a prompt "tool" reports a tool call, then answers "done";
//   - a prompt "exit" ends the process (run it only as a child).
func Agent(r io.Reader, w io.Writer) {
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
			if cwd, _ := m.Params["cwd"].(string); strings.HasSuffix(cwd, "/needs-auth") {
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
						"sessionId": session, "toolCall": map[string]any{"toolCallId": "t1", "title": "go test ./...", "kind": "execute", "name": "run_command", "rawInput": map[string]any{"CommandLine": "go test ./..."}}, // as agy asks
						"options": []any{map[string]any{"optionId": "yes", "name": "Allow", "kind": "allow_once"}, map[string]any{"optionId": "no", "name": "Reject", "kind": "reject_once"}},
					})
					chunk(session, string(got))
				case "hang":
					<-cancelled
					send(map[string]any{"id": id, "result": map[string]any{"stopReason": "cancelled"}})
					return
				case "tool":
					send(map[string]any{"method": "session/update", "params": map[string]any{
						"sessionId": session, "update": map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t2", "title": "Read README", "kind": "read"},
					}})
					chunk(session, "done")
				case "exit":
					os.Exit(3)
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
