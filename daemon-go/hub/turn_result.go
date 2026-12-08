package hub

// A finished turn's done card: what its own tool calls changed, its last
// test run and the PR it opened. Read from the calls as the history parse
// records them (callOutcome), never from git or the agent's prose, and only
// where the call says so: a test passed only when its exit code is the
// command's own, a PR only when `gh pr create` printed it.

import (
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/repowire/repowire/daemon-go/service/conversation"
)

// callOutcome is what one finished call did, kept small: an edit's line
// counts and paths, or a command with its exit code and the PR it opened.
type callOutcome struct {
	added, removed int
	paths          []string
	command        string
	exit           *int
	pr             string
}

// editOutcome counts an edit's diff, every line of it.
func editOutcome(edit *toolEditDetail) *callOutcome {
	out := &callOutcome{}
	for _, file := range edit.Files {
		if file.Path != "" && !slices.Contains(out.paths, file.Path) {
			out.paths = append(out.paths, file.Path)
		}
		for _, hunk := range file.Hunks {
			for _, line := range hunk.Lines {
				switch {
				case strings.HasPrefix(line, "+"):
					out.added++
				case strings.HasPrefix(line, "-"):
					out.removed++
				}
			}
		}
	}
	return out
}

var pullURL = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/\d+`)

// commandOutcome is a shell call's command and exit code, and the last PR
// URL its output printed if it ran `gh pr create`.
func commandOutcome(command string, exit *int, output string) *callOutcome {
	out := &callOutcome{command: command, exit: exit}
	if opensPR(command) {
		if found := pullURL.FindAllString(output, -1); len(found) > 0 {
			out.pr = found[len(found)-1]
		}
	}
	return out
}

// claudeOutcome reads a finished Edit, MultiEdit, Write, NotebookEdit or
// Bash call through the tool-call detail's readers. A failed edit changed
// nothing; a failed command still has its exit code.
func claudeOutcome(name string, input, item, entry map[string]any) *callOutcome {
	structured, _ := entry["toolUseResult"].(map[string]any)
	failed, _ := item["is_error"].(bool)
	switch name {
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		if failed {
			return nil
		}
		return editOutcome(claudeEdit(name, input, structured, math.MaxInt))
	case "Bash":
		bash := claudeBash(input, item, structured, contentText(item["content"]))
		exit := bash.ExitCode
		if background, _ := input["run_in_background"].(bool); background || stringField(structured, "backgroundTaskId") != "" {
			// Its result came back at once, before the command finished:
			// no exit code to read, whatever claudeBash infers.
			exit = nil
		}
		return commandOutcome(bash.Command, exit, bash.Output)
	}
	return nil
}

// codexOutcome reads a completed Codex item: a patch that didn't fail, or a
// command with its exit code.
func codexOutcome(item map[string]any, failed bool) *callOutcome {
	switch item["type"] {
	case "FileChange":
		if failed {
			return nil
		}
		return editOutcome(codexEdit(item, math.MaxInt))
	case "CommandExecution":
		var exit *int
		if code, ok := item["exit_code"].(float64); ok {
			value := int(code)
			exit = &value
		}
		return commandOutcome(codexCommand(item), exit, stringField(item, "aggregated_output"))
	}
	return nil
}

// turnResult folds a finished turn's calls, its subagents' included, into
// its card, in the order they ran: the last test run and the last PR win.
// nil when there is nothing to show.
func turnResult(calls []toolCall) *conversation.TurnResult {
	result := &conversation.TurnResult{}
	paths := map[string]bool{}
	var fold func(calls []toolCall)
	fold = func(calls []toolCall) {
		for _, call := range calls {
			if o := call.outcome; o != nil {
				if o.added > 0 || o.removed > 0 || len(o.paths) > 0 {
					if result.Changes == nil {
						result.Changes = &conversation.TurnChanges{}
					}
					result.Changes.Added += o.added
					result.Changes.Removed += o.removed
					for _, path := range o.paths {
						paths[path] = true
					}
				}
				if command, ran, passed := testRun(o.command, o.exit); ran {
					result.Tests = &conversation.TurnTests{Command: command, Passed: passed}
				}
				if o.pr != "" {
					result.PR = o.pr
				}
			}
			if call.Subagent != nil {
				fold(call.Subagent.ToolCalls)
			}
		}
	}
	fold(calls)
	if result.Changes != nil {
		result.Changes.Files = len(paths)
	}
	if result.Changes == nil && result.Tests == nil && result.PR == "" {
		return nil
	}
	return result
}

// --- Test runs -----------------------------------------------------------

// testRunners are the commands that run tests, the daemon's fixed list. A
// segment is a run when it starts with one; xcodebuild when it has a test
// action.
var testRunners = [][]string{
	{"go", "test"}, {"swift", "test"}, {"cargo", "test"},
	{"pytest"}, {"python", "-m", "pytest"}, {"python3", "-m", "pytest"}, {"uv", "run", "pytest"},
	{"vitest"}, {"npx", "vitest"},
	{"npm", "test"}, {"npm", "run", "test"}, {"pnpm", "test"}, {"yarn", "test"}, {"bun", "test"},
	{"make", "test"}, {"make", "check"},
}

// testRun reads command as a test run: the runner as it was run (without
// what came before it, `cd x &&` or `FOO=1`), and whether it passed when
// that is known. Known only when the runner's exit code is the command's
// own: no `||` before it (a passing `make build || go test` skips the
// tests), and after it nothing runs, or only `&&` stages and the command
// exited 0 (every stage ran and passed), or only pipe stages with pipefail
// set earlier in the same command. Otherwise it ran with no verdict, as when
// no exit code was recorded or it ran in the background.
func testRun(command string, exit *int) (string, bool, *bool) {
	segments := shellSegments(command)
	at := -1
	for i, segment := range segments {
		if isTestRun(segment.words) {
			at = i
		}
	}
	if at < 0 {
		return "", false, nil
	}
	// For display: the words rejoined, so quoting is lost (`-run 'A|B'`
	// reads -run A|B), and redirections left out.
	run := strings.Join(withoutRedirections(runnerWords(segments[at].words)), " ")
	if len(run) > 200 {
		run = run[:200]
	}
	if exit == nil || slices.ContainsFunc(segments[at:], func(s shellSegment) bool { return s.background }) ||
		slices.ContainsFunc(segments[:at], func(s shellSegment) bool { return s.next == "||" }) {
		return run, true, nil
	}
	passed := *exit == 0
	then := segments[at : len(segments)-1] // the runner and every stage after it but the last: their operators
	switch {
	case len(then) == 0:
		return run, true, &passed
	case allJoinedBy(then, "&&") && passed:
		return run, true, &passed
	case allJoinedBy(then, "|") && pipefailBefore(segments[:at]):
		return run, true, &passed
	}
	return run, true, nil
}

func allJoinedBy(segments []shellSegment, op string) bool {
	for _, segment := range segments {
		if segment.next != op {
			return false
		}
	}
	return true
}

// pipefailBefore reports whether one of segments sets pipefail: `set -o
// pipefail` or a flag cluster ending in o (`set -euo pipefail`), never `set
// +o pipefail`, which clears it. Each call is a fresh shell: an earlier
// call's setting doesn't count.
func pipefailBefore(segments []shellSegment) bool {
	return slices.ContainsFunc(segments, func(s shellSegment) bool {
		if len(s.words) < 3 || s.words[0] != "set" {
			return false
		}
		for i := 2; i < len(s.words); i++ {
			if flag := s.words[i-1]; s.words[i] == "pipefail" && strings.HasPrefix(flag, "-") && strings.HasSuffix(flag, "o") {
				return true
			}
		}
		return false
	})
}

// withoutRedirections drops redirections from words: `2>&1`, `>out.txt`,
// and `> out.txt` with its target.
func withoutRedirections(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		word := strings.TrimLeft(words[i], "0123456789&")
		if strings.HasPrefix(word, ">") || strings.HasPrefix(word, "<") {
			if strings.TrimLeft(word, "<>&") == "" {
				i++ // its target is the next word
			}
			continue
		}
		out = append(out, words[i])
	}
	return out
}

func isTestRun(words []string) bool {
	words = runnerWords(words)
	if len(words) == 0 {
		return false
	}
	if words[0] == "xcodebuild" {
		return slices.Contains(words[1:], "test") || slices.Contains(words[1:], "test-without-building")
	}
	for _, runner := range testRunners {
		if len(words) >= len(runner) && slices.Equal(words[:len(runner)], runner) {
			// `go test -c` builds a binary and `-list` names tests: neither runs them.
			if runner[0] == "go" && slices.ContainsFunc(words[2:], func(w string) bool {
				return w == "-c" || w == "-list" || strings.HasPrefix(w, "-list=")
			}) {
				return false
			}
			return true
		}
	}
	return false
}

// runnerWords drops what can precede a runner: VAR=val, env, time and
// timeout N.
func runnerWords(words []string) []string {
	for len(words) > 0 {
		switch word := words[0]; {
		case word == "env" || word == "time":
			words = words[1:]
		case word == "timeout":
			// Its options (-s KILL, --kill-after=5s) run up to the duration,
			// the first word that starts with a digit.
			words = words[1:]
			for len(words) > 0 && (words[0] == "" || words[0][0] < '0' || words[0][0] > '9') {
				words = words[1:]
			}
			if len(words) > 0 {
				words = words[1:]
			}
		case strings.Contains(word, "=") && !strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "="):
			words = words[1:]
		default:
			return words
		}
	}
	return words
}

// opensPR reports whether command runs `gh pr create`.
func opensPR(command string) bool {
	for _, segment := range shellSegments(command) {
		words := runnerWords(segment.words)
		if len(words) >= 3 && words[0] == "gh" && words[1] == "pr" && words[2] == "create" {
			return true
		}
	}
	return false
}

// shellSegment is one simple command and the operator after it: "&&",
// "||", ";", "|" or "" for the last.
type shellSegment struct {
	words      []string
	next       string
	background bool // ended by a lone `&`
}

// shellSegments splits a command on its operators, outside quotes; a
// newline reads as `;`. Enough to find a runner, not a shell.
func shellSegments(command string) []shellSegment {
	var out []shellSegment
	var words []string
	var word strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	end := func(op string, background bool) {
		endWord()
		if len(words) > 0 {
			out = append(out, shellSegment{words: words, next: op, background: background})
		} else if n := len(out); n > 0 && op != "" {
			out[n-1].next = op
		}
		words = nil
	}
	runes := []rune(command)
	var quote rune
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else if r == '\\' && quote == '"' && i+1 < len(runes) {
				i++
				word.WriteRune(runes[i])
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == '\\' && i+1 < len(runes):
			i++
			if runes[i] != '\n' {
				word.WriteRune(runes[i])
				inWord = true
			}
		case r == '&' && i+1 < len(runes) && runes[i+1] == '&':
			end("&&", false)
			i++
		case r == '|' && i+1 < len(runes) && runes[i+1] == '|':
			end("||", false)
			i++
		case r == '|' && i+1 < len(runes) && runes[i+1] == '&':
			end("|", false) // |& pipes stderr too
			i++
		case r == '|':
			end("|", false)
		case r == ';' || r == '\n':
			end(";", false)
		case r == '&' && (lastIs(&word, '>') || lastIs(&word, '<') || i+1 < len(runes) && runes[i+1] == '>'):
			// A redirection's & (2>&1, >&2, &>out): part of the word.
			word.WriteRune(r)
			inWord = true
		case r == '&':
			end(";", true)
		case r == ' ' || r == '\t':
			endWord()
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	end("", false)
	if n := len(out); n > 0 && !out[n-1].background {
		out[n-1].next = ""
	}
	return out
}

// lastIs reports whether the word being built ends with r.
func lastIs(word *strings.Builder, r rune) bool {
	s := word.String()
	return s != "" && rune(s[len(s)-1]) == r
}
