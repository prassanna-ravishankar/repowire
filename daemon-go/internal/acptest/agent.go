// Package acptest is a fake ACP agent for tests: in process on pipes, or as
// a child process of the test binary itself.
package acptest

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Env names the fake agent mode a re-executed test binary runs.
const Env = "ACP_FAKE_AGENT"

// SessionsEnv lists sessions the agent knows without having opened them in
// this process, as "id=cwd" pairs separated by ";": a conversation started
// in another client. session/list returns them, one per page, after the
// sessions this process opened.
const SessionsEnv = "ACP_FAKE_SESSIONS"

// ListStuckEnv makes session/list end every page with the cursor it was
// given (page-0 for the first), so a reader that trusts the cursor never
// finishes.
const ListStuckEnv = "ACP_FAKE_LIST_STUCK"

// ListEmptyEnv makes session/list answer {} instead of a page.
const ListEmptyEnv = "ACP_FAKE_LIST_EMPTY"

// ListDeafEnv makes session/list answer a page with a cursor larger than a
// pipe holds, then stop reading stdin: the next request's write blocks.
const ListDeafEnv = "ACP_FAKE_LIST_DEAF"

// MemoryFile, suffixed with a hash of the session id, in the session's cwd,
// holds the plain prompts that session was sent.
const MemoryFile = ".acp-fake-memory"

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
//   - session/load replays one agent_message_chunk, then answers; in a cwd
//     ending "/lost" the session is gone and it answers an error;
//   - session/list pages, one session per page, through the sessions this
//     process opened and those in SessionsEnv;
//   - a prompt streams its text back as two chunks and ends end_turn, and
//     is remembered in the cwd's MemoryFile, across processes;
//   - a prompt "recall" answers with what the cwd remembers;
//   - a prompt "permission" asks once and echoes the outcome it got;
//   - a prompt "hang" waits for session/cancel and ends cancelled;
//   - a prompt "deaf" ends its turn, then stops reading anything;
//   - a prompt "fs" asks the client to read a file and echoes the error code;
//   - a prompt "tool" reports a tool call, then answers "done";
//   - a prompt "edit" reports an edit_file call and its diff, as agy does;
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
	cwds := map[string]string{} // session -> cwd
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
			// Unique, as an agent's are, and naming the servers it was given.
			servers, _ := json.Marshal(m.Params["mcpServers"])
			sid := fmt.Sprintf("s-%d-%d-%s", os.Getpid(), len(cwds), servers)
			cwds[sid], _ = m.Params["cwd"].(string)
			send(map[string]any{"id": id, "result": map[string]any{"sessionId": sid}})
		case "session/load":
			cwd, _ := m.Params["cwd"].(string)
			if strings.HasSuffix(cwd, "/lost") {
				send(map[string]any{"id": id, "error": map[string]any{"code": -32002, "message": "Session not found"}})
				continue
			}
			cwds[session] = cwd
			chunk(session, "history")
			send(map[string]any{"id": id, "result": map[string]any{}})
		case "session/list":
			var known []map[string]any
			for sid, cwd := range cwds {
				known = append(known, map[string]any{"sessionId": sid, "cwd": cwd})
			}
			for _, pair := range strings.Split(os.Getenv(SessionsEnv), ";") {
				if sid, cwd, ok := strings.Cut(pair, "="); ok && sid != "" {
					known = append(known, map[string]any{"sessionId": sid, "cwd": cwd, "title": "outside " + sid})
				}
			}
			page := 0
			if cursor, _ := m.Params["cursor"].(string); cursor != "" {
				_, _ = fmt.Sscanf(cursor, "page-%d", &page)
			}
			result := map[string]any{"sessions": []any{}}
			if page < len(known) {
				result["sessions"] = []any{known[page]}
			}
			if page+1 < len(known) {
				result["nextCursor"] = fmt.Sprintf("page-%d", page+1)
			}
			if os.Getenv(ListStuckEnv) != "" {
				result["nextCursor"] = fmt.Sprintf("page-%d", page)
			}
			if os.Getenv(ListEmptyEnv) != "" {
				result = map[string]any{}
			}
			if os.Getenv(ListDeafEnv) != "" {
				result["nextCursor"] = strings.Repeat("c", 1<<20)
				send(map[string]any{"id": id, "result": result})
				time.Sleep(time.Hour) // never reads stdin again
			}
			send(map[string]any{"id": id, "result": result})
		case "session/close":
			send(map[string]any{"id": id, "result": map[string]any{}})
		case "session/cancel":
			cancelled <- struct{}{}
		case "session/prompt":
			prompt, _ := m.Params["prompt"].([]any)
			text, _ := prompt[0].(map[string]any)["text"].(string)
			memory := "" // a session it never opened remembers nothing
			if cwd, known := cwds[session]; known {
				memory = filepath.Join(cwd, MemoryFile+"-"+fmt.Sprintf("%x", sha256.Sum256([]byte(session)))[:16])
			}
			// A delivered message is wrapped as a hook would show it; its
			// command is the body. Anything else is echoed whole.
			command := text
			if lines := strings.Split(text, "\n"); len(lines) >= 3 && strings.HasPrefix(lines[0], "<peer-message") {
				command = lines[1]
			}
			if command == "deaf" {
				// Ends the turn, then stops reading: the client's next
				// write fills the pipe.
				send(map[string]any{"id": id, "result": map[string]any{"stopReason": "end_turn"}})
				time.Sleep(time.Hour) // not select{}: with nothing else running, that is a deadlock panic
			}
			go func(id json.RawMessage, session, command, text string) {
				switch command {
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
				case "edit":
					// As agy reports edit_file: the call, then its completion
					// with the file's whole old and new text.
					call := map[string]any{"sessionUpdate": "tool_call", "toolCallId": "e1", "name": "edit_file", "kind": "edit", "title": "File notes.txt", "status": "in_progress", "rawInput": map[string]any{"Path": "notes.txt", "Target": "two", "Replacement": "2"}}
					send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": session, "update": call}})
					send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": session, "update": map[string]any{"sessionUpdate": "usage_update", "used": 1, "size": 2}}})
					done := map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "e1", "status": "completed", "rawOutput": map[string]any{},
						"content": []any{map[string]any{"type": "diff", "path": "notes.txt", "oldText": "one\ntwo\nthree\n", "newText": "one\n2\nthree\n"}}}
					send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": session, "update": done}})
					chunk(session, "edited")
				case "exit":
					os.Exit(3)
				case "fail": // the prompt fails; the agent stays up
					send(map[string]any{"id": id, "error": map[string]any{"code": -32603, "message": "Internal error"}})
					return
				case "fs":
					chunk(session, string(ask("fs-1", "fs/read_text_file", map[string]any{"sessionId": session, "path": "/etc/hosts"})))
				case "recall":
					remembered, err := os.ReadFile(memory)
					if err != nil {
						remembered = []byte("nothing")
					}
					chunk(session, strings.TrimSpace(string(remembered)))
				default:
					if f, err := os.OpenFile(memory, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); memory != "" && err == nil {
						_, _ = f.WriteString(text + "\n")
						_ = f.Close()
					}
					half := len(text) / 2
					chunk(session, text[:half])
					chunk(session, text[half:])
				}
				send(map[string]any{"id": id, "result": map[string]any{"stopReason": "end_turn"}})
			}(id, session, command, text)
		default:
			if len(id) > 0 {
				send(map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "unknown " + m.Method}})
			}
		}
	}
}
