package hub_test

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/hub"
	"github.com/repowire/repowire/daemon-go/skills"
)

// Every skill the MCP server serves shows only tool calls the same server
// serves: a tool rename that leaves a skill teaching the old name fails
// here.
func TestServedSkillsCallOnlyServedTools(t *testing.T) {
	catalog, err := skills.Load()
	if err != nil {
		t.Fatal(err)
	}
	tools := mcpToolNames(t)
	checked := 0
	for _, f := range catalog.Files {
		if f.Binary || !strings.HasSuffix(f.URI, ".md") {
			continue
		}
		checked++
		for _, code := range codeSpans(string(f.Data)) {
			for _, name := range toolCalls(code) {
				if !tools[name] {
					t.Errorf("%s shows %s(...), which the MCP server does not serve", f.URI, name)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no skill text checked")
	}
}

// mcpToolNames is every tool the daemon's MCP server lists.
func mcpToolNames(t *testing.T) map[string]bool {
	t.Helper()
	tools, err := hub.AgentToolManifest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, tl := range tools {
		out[tl.Name] = true
	}
	if len(out) == 0 {
		t.Fatal("the MCP server lists no tools")
	}
	return out
}

// codeSpans are a markdown text's inline code spans and the fenced blocks
// that may show tool calls: untagged ones, or tagged text. A fence tagged
// with a programming language (```python, ```bash) holds that language's
// own calls (json.loads(, len(), so it is skipped.
func codeSpans(text string) []string {
	var out []string
	inFence, keep := false, false
	var fence []string
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") {
			if inFence {
				if keep {
					out = append(out, strings.Join(fence, "\n"))
				}
				fence = nil
			} else {
				lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				keep = lang == "" || lang == "text"
			}
			inFence = !inFence
			continue
		}
		if inFence {
			fence = append(fence, line)
			continue
		}
		for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(line, -1) {
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

var callPattern = regexp.MustCompile(`\b(?:mcp__repowire__)?([a-z][a-z_]*)\(`)

// toolCalls are the Repowire tool calls a code span shows: every lower_snake
// identifier followed by "(", bare (ask(...)) or with its MCP prefix
// (mcp__repowire__ask(...)). A method (json.loads() and another server's
// tool (mcp__other__x() are not ours.
func toolCalls(code string) []string {
	var out []string
	for _, m := range callPattern.FindAllStringSubmatchIndex(code, -1) {
		if m[0] > 0 && code[m[0]-1] == '.' {
			continue
		}
		name := code[m[2]:m[3]]
		if strings.HasPrefix(name, "mcp__") {
			continue
		}
		out = append(out, name)
	}
	return out
}

// The check reads every call in a span and skips what is not a Repowire
// tool call.
func TestSkillCallParsing(t *testing.T) {
	for code, want := range map[string][]string{
		"ask(peer_name=\"x\"); wait_on_akc(cid)":      {"ask", "wait_on_akc"},
		"mcp__repowire__notify_peer(peer_name=\"x\")": {"notify_peer"},
		"json.loads(raw)":                             nil,
		"mcp__other__fetch(url)":                      nil,
	} {
		if got := toolCalls(code); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("toolCalls(%q) = %v, want %v", code, got, want)
		}
	}
	md := "See `list_peers()` then:\n\n```\nask(x)\nack(y)\n```\n\n```python\nprint(len(x))\n```\n\n```bash\nfoo() { :; }\n```\n"
	var calls []string
	for _, span := range codeSpans(md) {
		calls = append(calls, toolCalls(span)...)
	}
	sort.Strings(calls)
	if strings.Join(calls, ",") != "ack,ask,list_peers" {
		t.Errorf("calls = %v, want ack, ask and list_peers only", calls)
	}
}
