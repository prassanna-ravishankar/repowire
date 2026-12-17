package hub_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/cli"
)

// repoRoot is the repository root: the directory above daemon-go.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude-plugin", "marketplace.json")); err != nil {
		t.Fatalf("no .claude-plugin/marketplace.json above daemon-go: %v", err)
	}
	return dir
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// The Claude Code plugin ships beside the binary (#448). This keeps the two
// from drifting apart: the plugin's version is the binary's, every
// marketplace entry resolves to a plugin of that name, every skill names its
// own directory and says what it is for, and every Repowire tool a skill
// shows a call to is one the daemon's MCP server serves.
func TestClaudePluginMatchesTheBinary(t *testing.T) {
	root := repoRoot(t)

	var plugin struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	readJSON(t, filepath.Join(root, ".claude-plugin", "plugin.json"), &plugin)
	if plugin.Version != cli.Version {
		t.Errorf(".claude-plugin/plugin.json version %q, binary %q: bump them together (docs/contributing/versioning.md)", plugin.Version, cli.Version)
	}

	var market struct {
		Plugins []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"plugins"`
	}
	readJSON(t, filepath.Join(root, ".claude-plugin", "marketplace.json"), &market)
	seen := map[string]bool{}
	for _, entry := range market.Plugins {
		if seen[entry.Name] {
			t.Errorf("marketplace lists %q twice", entry.Name)
		}
		seen[entry.Name] = true
		var manifest struct {
			Name string `json:"name"`
		}
		readJSON(t, filepath.Join(root, entry.Source, ".claude-plugin", "plugin.json"), &manifest)
		if manifest.Name != entry.Name {
			t.Errorf("marketplace entry %q (source %s) resolves to plugin %q", entry.Name, entry.Source, manifest.Name)
		}
	}
	if !seen[plugin.Name] {
		t.Errorf("the marketplace does not list the root plugin %q", plugin.Name)
	}

	tools := mcpToolNames(t)
	skills, err := filepath.Glob(filepath.Join(root, "skills", "*", "SKILL.md"))
	if err != nil || len(skills) == 0 {
		t.Fatalf("no skills found: %v", err)
	}
	for _, path := range skills {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		dir := filepath.Base(filepath.Dir(path))
		name, description := frontmatter(text)
		if name != dir {
			t.Errorf("skills/%s/SKILL.md names itself %q", dir, name)
		}
		if strings.TrimSpace(description) == "" {
			t.Errorf("skills/%s/SKILL.md has no description", dir)
		}
		for _, code := range codeSpans(text) {
			for _, name := range toolCalls(code) {
				if !tools[name] {
					t.Errorf("skills/%s/SKILL.md shows %s(...), which the MCP server does not serve", dir, name)
				}
			}
		}
	}
}

// frontmatter reads a SKILL.md's name and description. A YAML block
// scalar (description: > or |) is read from its indented lines, so an empty
// one is empty, not ">".
func frontmatter(text string) (name, description string) {
	body, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return "", ""
	}
	head, _, _ := strings.Cut(body, "\n---")
	lines := strings.Split(head, "\n")
	for i, line := range lines {
		key, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "name":
			name = value
		case "description":
			if strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
				var folded []string
				for _, next := range lines[i+1:] {
					if next != "" && next[0] != ' ' && next[0] != '\t' {
						break
					}
					folded = append(folded, strings.TrimSpace(next))
				}
				value = strings.TrimSpace(strings.Join(folded, " "))
			}
			description = value
		}
	}
	return name, description
}

// The drift check reads a block-scalar description.
func TestPluginDriftParsing(t *testing.T) {
	for text, want := range map[string]string{
		"---\nname: a\ndescription: >\n  folded over\n  two lines\n---\n": "folded over two lines",
		"---\nname: a\ndescription: |\n---\n":                             "",
		"---\nname: a\ndescription: plain\n---\n":                         "plain",
	} {
		if _, got := frontmatter(text); got != want {
			t.Errorf("frontmatter description of %q = %q, want %q", text, got, want)
		}
	}
}
