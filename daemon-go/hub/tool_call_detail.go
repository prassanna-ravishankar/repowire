package hub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// One tool call read whole: what it was given and what it did, for a reader
// who taps it (GET /peers/{peer}/tool-calls/{call_id}). The timeline keeps
// each call to a line; this reads the call's own transcript entries again,
// so the timeline stays light and nothing is stored twice.

const (
	toolDetailInputLimit  = 64 << 10 // the input, as the runtime recorded it
	toolDetailOutputLimit = 16 << 10 // a command's output, or a result's text
	toolDetailDiffLimit   = 64 << 10 // all of an edit's diff lines together
	toolDetailHitLimit    = 200      // a search's hits
)

type toolCallDetail struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Server         string            `json:"server,omitempty"`
	Tool           string            `json:"tool,omitempty"`
	Status         string            `json:"status"`
	Error          string            `json:"error,omitempty"`
	Kind           string            `json:"kind"` // edit, bash, search or other
	Input          string            `json:"input"`
	InputTruncated bool              `json:"input_truncated"`
	Edit           *toolEditDetail   `json:"edit,omitempty"`
	Bash           *toolBashDetail   `json:"bash,omitempty"`
	Search         *toolSearchDetail `json:"search,omitempty"`
	Result         *toolResultText   `json:"result,omitempty"`
}

type toolEditDetail struct {
	Files     []toolFileChange `json:"files"`
	Truncated bool             `json:"truncated"`
}

type toolFileChange struct {
	Path   string     `json:"path"`
	Change string     `json:"change"` // create, update or delete
	Hunks  []toolHunk `json:"hunks"`
}

// toolHunk is one hunk of a unified diff: each line keeps its mark, " ", "-"
// or "+".
type toolHunk struct {
	OldStart int      `json:"old_start"`
	NewStart int      `json:"new_start"`
	Lines    []string `json:"lines"`
}

type toolBashDetail struct {
	Command   string `json:"command"`
	Output    string `json:"output"`
	ExitCode  *int   `json:"exit_code"` // nil while running, or when not recorded
	Truncated bool   `json:"truncated"`
}

type toolSearchDetail struct {
	Pattern   string          `json:"pattern"`
	Hits      []toolSearchHit `json:"hits"`
	Truncated bool            `json:"truncated"`
}

type toolSearchHit struct {
	Path string `json:"path"`
	Line *int   `json:"line"` // nil for a file that matched, not a line
	Text string `json:"text,omitempty"`
}

type toolResultText struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

func (h *Hub) handlePeerToolCall(w http.ResponseWriter, r *http.Request) {
	peer, binding, ok := h.historyPeer(w, r)
	if !ok {
		return
	}
	id := r.PathValue("call_id")
	history := loadHistory(peer, binding, r.URL.Query().Get("session_id"))
	for _, path := range toolCallSources(history.Turns) {
		var detail *toolCallDetail
		switch history.Backend {
		case "claude-code":
			detail = claudeToolCallDetail(path, id)
		case acpHistoryBackend:
			detail = acpToolCallDetail(path, id)
		default:
			detail = codexToolCallDetail(path, id)
		}
		if detail != nil {
			writeJSON(w, http.StatusOK, detail)
			return
		}
	}
	writeJSONError(w, http.StatusNotFound, "tool call "+id+" is not in this agent's history")
}

// toolCallSources are the transcripts a peer's calls are in: its sessions',
// then their subagents', to the depth the timeline nests them. Only this
// peer's history, so a call id never reaches another agent's work.
func toolCallSources(turns []historyTurn) []string {
	paths := []string{}
	add := func(path string) {
		if path != "" && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	var threads func(calls []toolCall, depth int)
	threads = func(calls []toolCall, depth int) {
		for _, call := range calls {
			if call.thread == "" || depth >= subagentDepth {
				continue
			}
			if path := codexRolloutFor(call.thread); path != "" && !slices.Contains(paths, path) {
				add(path)
				for _, turn := range readCodexHistory(path).turns {
					threads(turn.ToolCalls, depth+1)
				}
			}
		}
	}
	for _, turn := range turns {
		add(turn.source)
	}
	for _, turn := range turns {
		switch turn.backend {
		case "claude-code":
			found, _ := filepath.Glob(filepath.Join(claudeSubagentDirFor(turn.source), "agent-*.jsonl"))
			for _, path := range found {
				add(path)
			}
		case "codex":
			threads(turn.ToolCalls, 0)
		}
	}
	return paths
}

// eachLineWith calls visit with each line of path that names needle, decoded;
// a transcript is read once, and only the lines about one call are decoded.
func eachLineWith(path, needle string, visit func(entry map[string]any)) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64*1024)
	quoted := []byte(strconv.Quote(needle))
	for {
		line, err := reader.ReadBytes('\n')
		if bytes.Contains(line, quoted) {
			var entry map[string]any
			if json.Unmarshal(line, &entry) == nil {
				visit(entry)
			}
		}
		if err != nil {
			return
		}
	}
}

// --- Claude Code ---------------------------------------------------------

// claudeToolCallDetail reads a call from its tool_use block and, once it
// ended, its tool_result block and the toolUseResult Claude Code records
// beside it: an edit's structuredPatch, a command's stdout and stderr.
func claudeToolCallDetail(path, id string) *toolCallDetail {
	var use, result map[string]any
	var recorded any
	eachLineWith(path, id, func(entry map[string]any) {
		message, _ := entry["message"].(map[string]any)
		items, _ := message["content"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			switch {
			case item["type"] == "tool_use" && item["id"] == id:
				use = item
			case item["type"] == "tool_result" && item["tool_use_id"] == id:
				result, recorded = item, entry["toolUseResult"]
			}
		}
	})
	if use == nil {
		return nil
	}
	name, _ := use["name"].(string)
	call := claudeCall(name)
	input, _ := use["input"].(map[string]any)
	raw, _ := json.Marshal(input)
	detail := &toolCallDetail{ID: id, Name: name, Server: call.Server, Tool: call.Tool, Status: toolRunning}
	detail.Input, detail.InputTruncated = capText(string(raw), toolDetailInputLimit)
	text := ""
	if result != nil {
		detail.Status = toolDone
		text = contentText(result["content"])
		if failed, _ := result["is_error"].(bool); failed {
			detail.Status, detail.Error = toolFailed, errorLine(text)
		}
	}
	structured, _ := recorded.(map[string]any)
	switch name {
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		detail.Kind = "edit"
		if detail.Status != toolFailed {
			detail.Edit = claudeEdit(name, input, structured, toolDetailDiffLimit)
		}
	case "Bash":
		detail.Kind = "bash"
		detail.Bash = claudeBash(input, result, structured, text)
	case "Grep", "Glob":
		detail.Kind = "search"
		detail.Search = &toolSearchDetail{Pattern: stringField(input, "pattern"), Hits: []toolSearchHit{}}
		if result != nil && detail.Status != toolFailed {
			detail.Search.Hits, detail.Search.Truncated = claudeHits(structured, text)
		}
	default:
		detail.Kind = "other"
	}
	// Any call's failure reads whole, not only its first line: a refused
	// edit or a bad pattern says why.
	if (detail.Kind == "other" || detail.Status == toolFailed && detail.Kind != "bash") && result != nil {
		out, cut := capText(text, toolDetailOutputLimit)
		detail.Result = &toolResultText{Text: out, Truncated: cut}
	}
	return detail
}

// claudeEdit reads an edit's diff, its lines kept to budget bytes (the
// detail's cap; session totals count them all).
func claudeEdit(name string, input, structured map[string]any, budget int) *toolEditDetail {
	path := firstNonEmptyString(stringField(structured, "filePath"), stringField(input, "file_path"), stringField(input, "notebook_path"))
	file := toolFileChange{Path: path, Change: "update", Hunks: []toolHunk{}}
	if structured["type"] == "create" {
		file.Change = "create"
	}
	cut := false
	if patch, ok := structured["structuredPatch"].([]any); ok && len(patch) > 0 {
		for _, raw := range patch {
			hunk, _ := raw.(map[string]any)
			lines := []string{}
			for _, line := range asSlice(hunk["lines"]) {
				text, _ := line.(string)
				lines = append(lines, text)
			}
			kept, short := spend(lines, &budget)
			cut = cut || short
			file.Hunks = append(file.Hunks, toolHunk{OldStart: intField(hunk, "oldStart"), NewStart: intField(hunk, "newStart"), Lines: kept})
			if short {
				break
			}
		}
		return &toolEditDetail{Files: []toolFileChange{file}, Truncated: cut}
	}
	// No patch recorded: a new file's content, or the strings an edit swapped.
	var lines []string
	switch {
	case file.Change == "create" || name == "Write":
		file.Change = "create"
		lines = marked("+", firstNonEmptyString(stringField(structured, "content"), stringField(input, "content")))
	case name == "MultiEdit":
		for _, raw := range asSlice(input["edits"]) {
			edit, _ := raw.(map[string]any)
			lines = append(lines, marked("-", stringField(edit, "old_string"))...)
			lines = append(lines, marked("+", stringField(edit, "new_string"))...)
		}
	default:
		lines = append(marked("-", stringField(input, "old_string")), marked("+", firstNonEmptyString(stringField(input, "new_string"), stringField(input, "new_source")))...)
	}
	kept, short := spend(lines, &budget)
	file.Hunks = append(file.Hunks, toolHunk{Lines: kept})
	return &toolEditDetail{Files: []toolFileChange{file}, Truncated: short}
}

var exitLine = regexp.MustCompile(`^Exit code (\d+)\n?`)

func claudeBash(input, result, structured map[string]any, text string) *toolBashDetail {
	bash := &toolBashDetail{Command: stringField(input, "command")}
	if result == nil {
		return bash
	}
	output := text
	if structured != nil {
		output = strings.TrimRight(stringField(structured, "stdout"), "\n")
		if stderr := strings.TrimRight(stringField(structured, "stderr"), "\n"); stderr != "" {
			output = strings.TrimLeft(output+"\n"+stderr, "\n")
		}
	}
	code := 0
	if failed, _ := result["is_error"].(bool); failed {
		// A failed command's result starts "Exit code N"; a refusal or an
		// interruption records none.
		if match := exitLine.FindStringSubmatch(text); match != nil {
			code, _ = strconv.Atoi(match[1])
			output = text[len(match[0]):]
		} else {
			bash.Output, bash.Truncated = capText(text, toolDetailOutputLimit)
			return bash
		}
	}
	if interrupted, _ := structured["interrupted"].(bool); !interrupted {
		bash.ExitCode = &code
	}
	bash.Output, bash.Truncated = capText(output, toolDetailOutputLimit)
	return bash
}

var hitLine = regexp.MustCompile(`^(.+?):(\d+)[:-](.*)$`)

// claudeHits reads a search's matches: the files Glob or Grep listed, or
// the path:line:text lines of Grep's content mode.
func claudeHits(structured map[string]any, text string) ([]toolSearchHit, bool) {
	hits := []toolSearchHit{}
	if content := stringField(structured, "content"); structured["mode"] == "content" && content != "" {
		text = content
	} else if names := asSlice(structured["filenames"]); len(names) > 0 {
		for _, raw := range names {
			if len(hits) == toolDetailHitLimit {
				return hits, true
			}
			path, _ := raw.(string)
			hits = append(hits, toolSearchHit{Path: path})
		}
		return hits, false
	}
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "Found ") || strings.HasPrefix(line, "No files found") {
			continue
		}
		if len(hits) == toolDetailHitLimit {
			return hits, true
		}
		if match := hitLine.FindStringSubmatch(line); match != nil {
			number, _ := strconv.Atoi(match[2])
			hit, _ := capText(match[3], 500)
			hits = append(hits, toolSearchHit{Path: match[1], Line: &number, Text: hit})
		} else {
			hits = append(hits, toolSearchHit{Path: line})
		}
	}
	return hits, false
}

// --- Codex ---------------------------------------------------------------

// codexToolCallDetail reads a call from its item_completed event: a
// command's output and exit code, a patch's unified diff per file. Codex
// records a call only once it completes, as the timeline lists it, so one
// without that event is not found.
func codexToolCallDetail(path, id string) *toolCallDetail {
	var payload, item map[string]any
	eachLineWith(path, id, func(entry map[string]any) {
		candidate, _ := entry["payload"].(map[string]any)
		inner, _ := candidate["item"].(map[string]any)
		if candidate["type"] == "item_completed" && inner["id"] == id {
			payload, item = candidate, inner
		}
	})
	if item == nil {
		return nil
	}
	call, ok := codexItemCall(payload)
	if !ok {
		return nil
	}
	given := map[string]any{}
	for key, value := range item {
		if !slices.Contains(codexOutputKeys, key) {
			given[key] = value
		}
	}
	raw, _ := json.Marshal(given)
	detail := &toolCallDetail{ID: id, Name: call.Name, Server: call.Server, Tool: call.Tool, Status: call.Status, Error: call.Error, Kind: "other"}
	detail.Input, detail.InputTruncated = capText(string(raw), toolDetailInputLimit)
	switch item["type"] {
	case "CommandExecution":
		detail.Kind = "bash"
		bash := &toolBashDetail{Command: codexCommand(item)}
		if code, ok := item["exit_code"].(float64); ok {
			exit := int(code)
			bash.ExitCode = &exit
		}
		bash.Output, bash.Truncated = capText(strings.TrimRight(stringField(item, "aggregated_output"), "\n"), toolDetailOutputLimit)
		detail.Bash = bash
	case "FileChange":
		detail.Kind = "edit"
		detail.Edit = codexEdit(item, toolDetailDiffLimit)
	case "McpToolCall":
		text := ""
		if result, ok := item["result"].(map[string]any); ok {
			text = contentText(result["content"])
		}
		out, cut := capText(firstNonEmptyString(text, stringField(item, "error")), toolDetailOutputLimit)
		detail.Result = &toolResultText{Text: out, Truncated: cut}
	}
	return detail
}

// codexOutputKeys are what a completed item did, not what it was given: they
// read in the detail's bash, edit or result, never twice in its input.
var codexOutputKeys = []string{"aggregated_output", "stdout", "stderr", "result", "changes", "duration"}

func codexCommand(item map[string]any) string {
	if parts, ok := item["command"].([]any); ok && len(parts) > 0 {
		last, _ := parts[len(parts)-1].(string)
		return last
	}
	return stringField(item, "command")
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// codexEdit reads a patch's diff per file, its lines kept to budget bytes.
func codexEdit(item map[string]any, budget int) *toolEditDetail {
	changes, _ := item["changes"].(map[string]any)
	paths := make([]string, 0, len(changes))
	for path := range changes {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	edit := &toolEditDetail{Files: []toolFileChange{}}
	for _, path := range paths {
		change, _ := changes[path].(map[string]any)
		file := toolFileChange{Path: path, Change: firstNonEmptyString(stringField(change, "type"), "update"), Hunks: []toolHunk{}}
		if file.Change == "add" {
			file.Change = "create"
		}
		diff := stringField(change, "unified_diff")
		if diff == "" {
			diff = stringField(change, "content")
			if diff != "" {
				file.Hunks = append(file.Hunks, toolHunk{Lines: marked("+", diff)})
				diff = ""
			}
		}
		var hunk *toolHunk
		for line := range strings.SplitSeq(strings.TrimRight(diff, "\n"), "\n") {
			if match := hunkHeader.FindStringSubmatch(line); match != nil {
				old, _ := strconv.Atoi(match[1])
				next, _ := strconv.Atoi(match[2])
				file.Hunks = append(file.Hunks, toolHunk{OldStart: old, NewStart: next, Lines: []string{}})
				hunk = &file.Hunks[len(file.Hunks)-1]
				continue
			}
			if hunk == nil || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "+++") {
				continue
			}
			hunk.Lines = append(hunk.Lines, line)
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

// --- Caps ----------------------------------------------------------------

// capText keeps text to limit bytes, cut at a rune, and says whether it cut.
func capText(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}

// spend keeps whole lines while budget lasts, and says whether it dropped any.
func spend(lines []string, budget *int) ([]string, bool) {
	for i, line := range lines {
		if *budget < len(line)+1 {
			return lines[:i], true
		}
		*budget -= len(line) + 1
	}
	return lines, false
}

// marked is text as diff lines, each with mark.
func marked(mark, text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = mark + line
	}
	return lines
}

func asSlice(value any) []any {
	values, _ := value.([]any)
	return values
}

func intField(item map[string]any, key string) int {
	number, _ := item[key].(float64)
	return int(number)
}
