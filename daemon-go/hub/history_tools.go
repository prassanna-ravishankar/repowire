package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Tool calls in agent history form a tree: a turn's own calls, and under a
// call that started a subagent, that subagent's calls, to any depth. The
// daemon groups it so clients only render it.
//
// Older readers treat tool_calls as {name, input}[]: every other field is
// optional, and a status that is absent means done.

const (
	toolRunning = "running"
	toolDone    = "done"
	toolFailed  = "failed"
)

type toolCall struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// Server and Tool split an MCP call's name, for both runtimes: Claude
	// names it mcp__<server>__<tool>, Codex records server and tool. Empty
	// for a built-in tool.
	Server    string       `json:"server,omitempty"`
	Tool      string       `json:"tool,omitempty"`
	Input     string       `json:"input"`
	Status    string       `json:"status,omitempty"`
	Error     string       `json:"error,omitempty"` // first line of a failed call's result
	StartedAt string       `json:"started_at,omitempty"`
	EndedAt   string       `json:"ended_at,omitempty"`
	Subagent  *subagentRun `json:"subagent,omitempty"`

	agentID string // Claude: the subagent its result names
	async   bool   // Claude: the call returned before its subagent finished
	thread  string // Codex: the subagent thread it started
	// input is an edit's or a Bash call's whole input, kept from its
	// tool_use to its result (Claude); outcome is what it did, read then
	// for the turn's done card (turnResult).
	input   map[string]any
	outcome *callOutcome
}

// claudeCall is a Claude Code tool call by its name, its MCP server and
// tool split out of mcp__<server>__<tool>.
func claudeCall(name string) toolCall {
	call := toolCall{Name: name}
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if server, tool, ok := strings.Cut(rest, "__"); ok && server != "" && tool != "" {
			call.Server, call.Tool = server, tool
		}
	}
	return call
}

type subagentRun struct {
	ID          string     `json:"id"`
	Type        string     `json:"type,omitempty"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status"`
	StartedAt   string     `json:"started_at,omitempty"`
	EndedAt     string     `json:"ended_at,omitempty"`
	Text        string     `json:"text"`
	ToolCalls   []toolCall `json:"tool_calls"`
}

// subagentDepth bounds nesting, so a cycle in runtime metadata cannot recurse
// without end.
const subagentDepth = 6

// errorLine is the first non-empty line of a failed call's result.
func errorLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if len(line) > 200 {
				line = line[:197] + "..."
			}
			return line
		}
	}
	return "failed"
}

func cloneCalls(calls []toolCall) []toolCall {
	out := make([]toolCall, len(calls))
	copy(out, calls)
	return out
}

func msTime(value any) string {
	ms, ok := value.(float64)
	if !ok || ms <= 0 {
		return ""
	}
	return time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339Nano)
}

// withSubagents returns turn's tool calls with each subagent's run nested
// under the call that started it. It reads the subagents' own transcripts,
// so it runs only for the turns a response returns.
func withSubagents(turn *historyTurn) []toolCall {
	if turn == nil || turn.source == "" {
		return nil
	}
	switch turn.backend {
	case "claude-code":
		return claudeSubagents(turn.ToolCalls, claudeSubagentIndex(turn.source), 0)
	case "codex":
		return codexSubagents(turn.ToolCalls, 0)
	}
	return nil
}

// --- Claude Code ---------------------------------------------------------

// Claude Code writes each subagent to <session>/subagents/agent-<id>.jsonl
// beside the session's transcript, with agent-<id>.meta.json naming the tool
// call that started it (toolUseId). Nested subagents share the directory.

type claudeSubagentMeta struct {
	AgentType   string `json:"agentType"`
	Description string `json:"description"`
	ToolUseID   string `json:"toolUseId"`
	Finished    *bool  `json:"finished"`
	agentID     string
	path        string
}

type claudeSubagentDir struct {
	dir     string
	byCall  map[string]claudeSubagentMeta
	byAgent map[string]claudeSubagentMeta
}

// claudeSubagentDirFor is the subagents directory of a session transcript, or
// of the session a subagent transcript belongs to.
func claudeSubagentDirFor(source string) string {
	if filepath.Base(filepath.Dir(source)) == "subagents" {
		return filepath.Dir(source)
	}
	return filepath.Join(strings.TrimSuffix(source, filepath.Ext(source)), "subagents")
}

func claudeSubagentIndex(source string) *claudeSubagentDir {
	index := &claudeSubagentDir{dir: claudeSubagentDirFor(source), byCall: map[string]claudeSubagentMeta{}, byAgent: map[string]claudeSubagentMeta{}}
	metas, _ := filepath.Glob(filepath.Join(index.dir, "agent-*.meta.json"))
	for _, path := range metas {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var meta claudeSubagentMeta
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		meta.agentID = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "agent-"), ".meta.json")
		meta.path = filepath.Join(index.dir, "agent-"+meta.agentID+".jsonl")
		index.byAgent[meta.agentID] = meta
		if meta.ToolUseID != "" {
			index.byCall[meta.ToolUseID] = meta
		}
	}
	return index
}

// find is the subagent call started: by the meta's toolUseId, else by the
// agent id its result named (a transcript without meta files).
func (d *claudeSubagentDir) find(call toolCall) (claudeSubagentMeta, bool) {
	if meta, ok := d.byCall[call.ID]; ok {
		return meta, true
	}
	if call.agentID == "" {
		return claudeSubagentMeta{}, false
	}
	if meta, ok := d.byAgent[call.agentID]; ok {
		return meta, true
	}
	path := filepath.Join(d.dir, "agent-"+call.agentID+".jsonl")
	if _, err := os.Stat(path); err != nil {
		return claudeSubagentMeta{}, false
	}
	return claudeSubagentMeta{agentID: call.agentID, path: path}, true
}

// claudeAsyncQuiet is how long an unfinished background subagent's
// transcript may stay unwritten before it is read as done: older Claude Code
// versions record no finished flag.
const claudeAsyncQuiet = 10 * time.Minute

func claudeSubagents(calls []toolCall, index *claudeSubagentDir, depth int) []toolCall {
	out := cloneCalls(calls)
	if depth >= subagentDepth {
		return out
	}
	for i := range out {
		call := &out[i]
		meta, ok := index.find(*call)
		if !ok {
			continue
		}
		info, err := os.Stat(meta.path)
		if err != nil {
			continue
		}
		turns := claudeHistories.turns(meta.path)
		run := &subagentRun{ID: meta.agentID, Type: meta.AgentType, Description: meta.Description, ToolCalls: []toolCall{}}
		for _, turn := range turns {
			if run.StartedAt == "" {
				run.StartedAt = turn.Timestamp
			}
			if turn.Role != "assistant" {
				continue
			}
			run.ToolCalls = append(run.ToolCalls, turn.ToolCalls...)
			if turn.Text != "" {
				run.Text = turn.Text
			}
		}
		run.ToolCalls = claudeSubagents(run.ToolCalls, index, depth+1)
		switch {
		case call.Status == toolFailed:
			run.Status = toolFailed
		case meta.Finished != nil && *meta.Finished:
			run.Status = toolDone
		case meta.Finished != nil, call.Status == toolRunning:
			run.Status = toolRunning
		case call.async && time.Since(info.ModTime()) < claudeAsyncQuiet:
			run.Status = toolRunning
		default:
			run.Status = toolDone
		}
		if run.Status != toolRunning {
			run.EndedAt = info.ModTime().UTC().Format(time.RFC3339Nano)
			if len(turns) > 0 && turns[len(turns)-1].Timestamp != "" {
				run.EndedAt = turns[len(turns)-1].Timestamp
			}
		}
		if run.Status == toolRunning && call.Status == toolDone {
			// A background subagent: its call returned at once, but the work
			// it started is what a reader is waiting on.
			call.Status, call.EndedAt = toolRunning, ""
		}
		call.Subagent = run
	}
	return out
}

// claudeToolResult applies a tool_result block to the call it answers.
func claudeToolResult(call *toolCall, item map[string]any, entry map[string]any) {
	call.EndedAt, _ = entry["timestamp"].(string)
	call.Status = toolDone
	if isError, _ := item["is_error"].(bool); isError {
		call.Status = toolFailed
		call.Error = errorLine(contentText(item["content"]))
	}
	if call.input != nil {
		call.outcome = claudeOutcome(call.Name, call.input, item, entry)
		call.input = nil
	}
	if result, ok := entry["toolUseResult"].(map[string]any); ok {
		if id, _ := result["agentId"].(string); id != "" {
			call.agentID = id
		}
		if async, _ := result["isAsync"].(bool); async {
			call.async = true
		}
	}
}

// --- Codex ---------------------------------------------------------------

// Codex records each finished tool item as an item_completed event with its
// status and times. A subagent is a thread of its own, in its own rollout;
// the parent's SubAgentActivity items name it.

// codexItemCall is the tool call a completed rollout item records, named as
// the Codex bridge names live calls (completedToolCall).
func codexItemCall(payload map[string]any) (toolCall, bool) {
	item, _ := payload["item"].(map[string]any)
	id, _ := item["id"].(string)
	call := toolCall{ID: id, StartedAt: msTime(payload["started_at_ms"]), EndedAt: msTime(payload["completed_at_ms"]), Status: toolDone}
	switch item["type"] {
	case "CommandExecution":
		call.Name = "exec_command"
		if parts, ok := item["command"].([]any); ok && len(parts) > 0 {
			call.Input, _ = parts[len(parts)-1].(string)
		} else {
			call.Input, _ = item["command"].(string)
		}
		if code, ok := item["exit_code"].(float64); ok && code != 0 {
			call.Status = toolFailed
			call.Error = errorLine(stringField(item, "aggregated_output"))
			if call.Error == "failed" {
				call.Error = "exit code " + strconv.Itoa(int(code))
			}
		}
	case "McpToolCall":
		call.Server, call.Tool = stringField(item, "server"), stringField(item, "tool")
		call.Name = strings.Trim(call.Server+"__"+call.Tool, "_")
		call.Input = toolSummary(item["arguments"])
	case "FileChange":
		call.Name = "apply_patch"
		changes, _ := item["changes"].(map[string]any)
		paths := make([]string, 0, len(changes))
		for path := range changes {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		call.Input = strings.Join(paths, ", ")
	case "ImageView":
		call.Name, call.Input = "view_image", stringField(item, "path")
	case "WebSearch":
		call.Name, call.Input = "web_search", stringField(item, "query")
	case "CollabAgentToolCall":
		call.Name, call.Input = stringField(item, "tool"), stringField(item, "prompt")
	case "SubAgentActivity":
		if item["kind"] != "started" {
			return toolCall{}, false
		}
		// The call stands for the subagent: running until the parent
		// records it completed (readCodexHistory).
		call.Name, call.Input = "spawn_agent", stringField(item, "agent_path")
		call.thread = stringField(item, "agent_thread_id")
		call.Status, call.EndedAt = toolRunning, ""
	default:
		return toolCall{}, false
	}
	if call.Name == "" {
		return toolCall{}, false
	}
	if status, _ := item["status"].(string); status == "failed" {
		call.Status = toolFailed
		if call.Error == "" {
			call.Error = errorLine(firstNonEmptyString(stringField(item, "error"), stringField(item, "aggregated_output"), stringField(item, "stderr")))
		}
	}
	if len(call.Input) > 300 {
		call.Input = call.Input[:297] + "..."
	}
	call.outcome = codexOutcome(item, call.Status == toolFailed)
	return call, true
}

func stringField(item map[string]any, key string) string {
	if text, ok := item[key].(string); ok {
		return text
	}
	if value, ok := item[key].(map[string]any); ok {
		if message, _ := value["message"].(string); message != "" {
			return message
		}
	}
	return ""
}

// codexRolloutFor finds the rollout of a Codex thread.
func codexRolloutFor(thread string) string {
	home, _ := os.UserHomeDir()
	found, _ := filepath.Glob(filepath.Join(home, ".codex", "sessions", "*", "*", "*", "rollout-*"+thread+".jsonl"))
	if len(found) == 0 {
		return ""
	}
	return found[len(found)-1]
}

func codexSubagents(calls []toolCall, depth int) []toolCall {
	out := cloneCalls(calls)
	if depth >= subagentDepth {
		return out
	}
	for i := range out {
		call := &out[i]
		if call.thread == "" {
			continue
		}
		run := &subagentRun{ID: call.thread, Status: call.Status, ToolCalls: []toolCall{}}
		if path := codexRolloutFor(call.thread); path != "" {
			history := readCodexHistory(path)
			run.Type, run.Description = history.role, history.task
			for _, turn := range history.turns {
				if run.StartedAt == "" {
					run.StartedAt = turn.Timestamp
				}
				if turn.Role != "assistant" {
					continue
				}
				run.ToolCalls = append(run.ToolCalls, turn.ToolCalls...)
				if turn.Text != "" {
					run.Text = turn.Text
				}
				if run.Status != toolRunning {
					run.EndedAt = turn.Timestamp
				}
			}
			run.ToolCalls = codexSubagents(run.ToolCalls, depth+1)
		}
		call.Subagent = run
	}
	return out
}
