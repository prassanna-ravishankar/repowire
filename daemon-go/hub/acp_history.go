package hub

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
)

// The history of a peer the daemon runs over ACP (agy) is the transcript the
// plug writes for its session (service/acp_transcript.go): a prompt line per
// turn, the ACP updates as they came, and a turn_end. This reads it into
// the same turns, tool calls, details and edit tallies as the Claude and
// Codex readers, so the timeline, its pages and search, /tool-calls/<id>,
// provenance and session changes need nothing of their own.

const acpHistoryBackend = string(proto.AgentAntigravity)

// acpCallState is one tool call's updates merged, in order: ACP sends a
// tool_call, then tool_call_updates carrying only what changed.
type acpCallState struct {
	fields           map[string]any
	started, updated string // timestamps
}

func (c *acpCallState) merge(update map[string]any, ts string) {
	if c.fields == nil {
		c.fields, c.started = map[string]any{}, ts
	}
	for k, v := range update {
		if v != nil {
			c.fields[k] = v
		}
	}
	c.updated = ts
}

func (c *acpCallState) str(k string) string { return stringField(c.fields, k) }

// call is the merged call as the timeline shows it.
func (c *acpCallState) call() toolCall {
	call := toolCall{
		ID:        c.str("toolCallId"),
		Name:      firstNonEmptyString(c.str("name"), c.str("title"), c.str("kind"), "tool"),
		Input:     toolSummary(firstNonNil(c.fields["rawInput"], c.fields["args"])),
		Status:    acpStatus(c.str("status")),
		StartedAt: c.started,
	}
	if call.Status != toolRunning {
		call.EndedAt = c.updated
	}
	if call.Status == toolFailed {
		call.Error = errorLine(firstNonEmptyString(acpContentText(c.fields["content"]), acpOutputText(c.fields["rawOutput"]), "failed"))
	}
	switch c.str("kind") {
	case "edit", "delete", "move":
		if call.Status == toolDone {
			call.outcome = editOutcome(acpEdit(c.fields["content"], math.MaxInt))
		}
	case "execute":
		exit := acpExitCode(c.fields["rawOutput"])
		call.outcome = commandOutcome(acpCommand(c), exit, acpOutputText(c.fields["rawOutput"]))
	}
	return call
}

func firstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

// acpStatus maps ACP's pending, in_progress, completed and failed.
func acpStatus(status string) string {
	switch status {
	case "completed":
		return toolDone
	case "failed":
		return toolFailed
	}
	return toolRunning
}

func acpCommand(c *acpCallState) string {
	input, _ := c.fields["rawInput"].(map[string]any)
	return firstNonEmptyString(stringField(input, "CommandLine"), stringField(input, "command"), c.str("title"))
}

func acpExitCode(raw any) *int {
	out, _ := raw.(map[string]any)
	code, ok := out["exit_code"].(float64)
	if !ok {
		return nil
	}
	value := int(code)
	return &value
}

func acpOutputText(raw any) string {
	if text, ok := raw.(string); ok {
		return text
	}
	out, _ := raw.(map[string]any)
	return stringField(out, "output")
}

// acpContentText is the text of a call's content items.
func acpContentText(raw any) string {
	parts := []string{}
	for _, value := range asSlice(raw) {
		item, _ := value.(map[string]any)
		if item["type"] == "content" {
			if text := contentText(item["content"]); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// acpEdit is a call's diff content items as unified hunks, its lines kept
// to budget bytes. ACP sends a file's whole old and new text.
func acpEdit(raw any, budget int) *toolEditDetail {
	edit := &toolEditDetail{Files: []toolFileChange{}}
	for _, value := range asSlice(raw) {
		item, _ := value.(map[string]any)
		if item["type"] != "diff" {
			continue
		}
		old, hadOld := item["oldText"].(string)
		file := toolFileChange{Path: stringField(item, "path"), Change: "update", Hunks: lineHunks(old, stringField(item, "newText"))}
		if !hadOld {
			file.Change = "create"
		}
		for i := range file.Hunks {
			kept, short := spend(file.Hunks[i].Lines, &budget)
			file.Hunks[i].Lines = kept
			if short {
				file.Hunks = file.Hunks[:i+1]
				edit.Truncated = true
				break
			}
		}
		edit.Files = append(edit.Files, file)
		if edit.Truncated {
			break
		}
	}
	return edit
}

// readACPHistory reads a transcript into a user turn per prompt and an
// assistant turn per prompt's answer: its text and its tool calls.
func readACPHistory(path string) []historyTurn {
	turns := []historyTurn{}
	assistants := map[string]int{}                 // turn id -> index in turns
	calls := map[string]map[string]*acpCallState{} // turn id -> call id -> state
	order := map[string][]string{}                 // turn id -> call ids, first seen first
	for offset, entry := range readJSONLines(path) {
		ts, session, turn := stringField(entry, "ts"), stringField(entry, "session_id"), stringField(entry, "turn_id")
		switch entry["type"] {
		case "prompt":
			raw := stringField(entry, "text")
			turns = append(turns, historyTurn{
				Role: "user", Text: proto.StripRecall(raw), Timestamp: ts, SessionID: session, TurnID: turn + ":prompt", ToolCalls: []toolCall{}, LineOffset: offset,
				runtime: turnRuntime{backend: acpHistoryBackend, raw: raw, reminder: stringField(entry, "kind") == "reminder"}, source: path, backend: acpHistoryBackend,
			})
		case "update":
			update, _ := entry["update"].(map[string]any)
			kind := stringField(update, "sessionUpdate")
			if kind != "agent_message_chunk" && kind != "tool_call" && kind != "tool_call_update" {
				continue
			}
			index, ok := assistants[turn]
			if !ok {
				turns = append(turns, historyTurn{Role: "assistant", Timestamp: ts, SessionID: session, TurnID: turn, ToolCalls: []toolCall{}, LineOffset: offset, source: path, backend: acpHistoryBackend})
				index = len(turns) - 1
				assistants[turn] = index
			}
			if kind == "agent_message_chunk" {
				content, _ := update["content"].(map[string]any)
				turns[index].Text += stringField(content, "text")
				continue
			}
			id := stringField(update, "toolCallId")
			if id == "" {
				continue
			}
			if calls[turn] == nil {
				calls[turn] = map[string]*acpCallState{}
			}
			state := calls[turn][id]
			if state == nil {
				state = &acpCallState{}
				calls[turn][id] = state
				order[turn] = append(order[turn], id)
			}
			state.merge(update, ts)
		}
	}
	for turn, index := range assistants {
		for _, id := range order[turn] {
			turns[index].ToolCalls = append(turns[index].ToolCalls, calls[turn][id].call())
		}
	}
	return turns
}

// acpToolCallDetail is the call id's detail from a transcript.
func acpToolCallDetail(path, id string) *toolCallDetail {
	state := &acpCallState{}
	eachLineWith(path, id, func(entry map[string]any) {
		update, _ := entry["update"].(map[string]any)
		if entry["type"] == "update" && stringField(update, "toolCallId") == id {
			state.merge(update, stringField(entry, "ts"))
		}
	})
	if state.fields == nil {
		return nil
	}
	call := state.call()
	detail := &toolCallDetail{ID: id, Name: call.Name, Status: call.Status, Error: call.Error, Kind: "other"}
	input, _ := json.Marshal(firstNonNil(state.fields["rawInput"], state.fields["args"]))
	detail.Input, detail.InputTruncated = capText(string(input), toolDetailInputLimit)
	output := firstNonEmptyString(acpOutputText(state.fields["rawOutput"]), acpContentText(state.fields["content"]))
	switch state.str("kind") {
	case "edit", "delete", "move":
		detail.Kind = "edit"
		detail.Edit = acpEdit(state.fields["content"], toolDetailDiffLimit)
	case "execute":
		detail.Kind = "bash"
		bash := &toolBashDetail{Command: acpCommand(state), ExitCode: acpExitCode(state.fields["rawOutput"])}
		bash.Output, bash.Truncated = capText(strings.TrimRight(output, "\r\n"), toolDetailOutputLimit)
		detail.Bash = bash
	default:
		text, cut := capText(output, toolDetailOutputLimit)
		detail.Result = &toolResultText{Text: text, Truncated: cut}
	}
	return detail
}

// acpLine counts a completed edit's diff once.
func (t *editTally) acpLine(line []byte) {
	if !bytes.Contains(line, []byte(`"tool_call_update"`)) || !bytes.Contains(line, []byte(`"diff"`)) {
		return
	}
	var entry map[string]any
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	update, _ := entry["update"].(map[string]any)
	id := stringField(update, "toolCallId")
	if stringField(update, "status") != "completed" || id == "" || t.acpCounted[id] {
		return
	}
	if t.acpCounted == nil {
		t.acpCounted = map[string]bool{}
	}
	t.acpCounted[id] = true
	t.count(acpEdit(update["content"], math.MaxInt))
}

// --- line diff ---------------------------------------------------------------

const (
	diffContext = 3
	// diffCells bounds the line-diff table; past it, the changed middle is
	// shown as removed then added.
	diffCells = 4 << 20
)

type diffOp struct {
	mark byte // ' ', '-' or '+'
	text string
}

// lineHunks is old to new as unified hunks with three lines of context.
func lineHunks(old, new string) []toolHunk {
	a, b := splitDiffLines(old), splitDiffLines(new)
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	ops := make([]diffOp, 0, len(a)+len(b))
	for _, line := range a[:prefix] {
		ops = append(ops, diffOp{' ', line})
	}
	ops = append(ops, middleOps(a[prefix:len(a)-suffix], b[prefix:len(b)-suffix])...)
	for _, line := range a[len(a)-suffix:] {
		ops = append(ops, diffOp{' ', line})
	}
	hunks := hunksOf(ops)
	if len(a) == 0 {
		for i := range hunks {
			hunks[i].OldStart = 0 // a new file, as unified diffs number it
		}
	}
	return hunks
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// middleOps diffs the changed middle by longest common subsequence.
func middleOps(a, b []string) []diffOp {
	ops := []diffOp{}
	if len(a)*len(b) > diffCells {
		for _, line := range a {
			ops = append(ops, diffOp{'-', line})
		}
		for _, line := range b {
			ops = append(ops, diffOp{'+', line})
		}
		return ops
	}
	// lcs[i][j]: the common subsequence of a[i:] and b[j:].
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i, j = i+1, j+1
		case i < len(a) && (j == len(b) || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, diffOp{'-', a[i]}) // a removal before its replacement
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	return ops
}

// hunksOf groups ops into hunks: each change with its context, hunks
// whose context meets merged.
func hunksOf(ops []diffOp) []toolHunk {
	oldNo, newNo := make([]int, len(ops)+1), make([]int, len(ops)+1)
	oldNo[0], newNo[0] = 1, 1
	for i, op := range ops {
		oldNo[i+1], newNo[i+1] = oldNo[i], newNo[i]
		if op.mark != '+' {
			oldNo[i+1]++
		}
		if op.mark != '-' {
			newNo[i+1]++
		}
	}
	hunks := []toolHunk{}
	for i := 0; i < len(ops); {
		if ops[i].mark == ' ' {
			i++
			continue
		}
		start, end := max(0, i-diffContext), i
		for j := i; j < len(ops) && j <= end+2*diffContext; j++ {
			if ops[j].mark != ' ' {
				end = j
			}
		}
		end = min(len(ops)-1, end+diffContext)
		hunk := toolHunk{OldStart: oldNo[start], NewStart: newNo[start], Lines: make([]string, 0, end-start+1)}
		for _, op := range ops[start : end+1] {
			hunk.Lines = append(hunk.Lines, string(op.mark)+op.text)
		}
		hunks = append(hunks, hunk)
		i = end + 1
	}
	return hunks
}
