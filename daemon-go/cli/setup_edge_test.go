package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/service"
)

// Edge cases from the #1025 review: users' own config files, each of which
// setup used to damage or loop on.

// failingClaude removes like Claude, fails every add (echoing the secret it
// was given, as a CLI error might), and fails add-json too when
// $HOME/addjson.fail exists, else writes the entry it was given back.
func failingClaude(t *testing.T, binDir string) {
	t.Helper()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$HOME/claude.calls"
case "$1 $2" in
"mcp remove") printf '{"numStartups": 3, "mcpServers": {}}\n' > "$HOME/.claude.json" ;;
"mcp add") echo "bad value: $*" >&2; exit 1 ;;
"mcp add-json") [ -e "$HOME/addjson.fail" ] && exit 1
  printf '{"numStartups": 3, "mcpServers": {"%s": %s}}\n' "$5" "$6" > "$HOME/.claude.json" ;;
esac
exit 0
`
	writeFile(t, filepath.Join(binDir, "claude"), script)
	if err := os.Chmod(filepath.Join(binDir, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestReplacingAClaudeServerPutsTheOldOneBackWhenTheAddFails(t *testing.T) {
	for _, viaCLI := range []bool{true, false} {
		homeDir, binDir := setupHome(t)
		failingClaude(t, binDir)
		if !viaCLI {
			writeFile(t, filepath.Join(homeDir, "addjson.fail"), "")
		}
		old := `{"command": "bun", "args": ["/old/server.ts"], "env": {"REPOWIRE_AUTH_TOKEN": "old-secret"}}`
		writeFile(t, filepath.Join(homeDir, ".claude.json"), `{"numStartups": 3, "mcpServers": {"repowire-channel": `+old+`}}`)
		command := "bun"
		_, err := ensureClaudeMCP(service.MCPServerSpec{Name: "repowire-channel", Type: "stdio", Command: &command, Args: []string{"/new/server.ts"}, Env: map[string]string{"REPOWIRE_AUTH_TOKEN": "new-secret"}})
		if err == nil || !strings.Contains(err.Error(), "back in place") {
			t.Fatalf("viaCLI=%v: err = %v", viaCLI, err)
		}
		if strings.Contains(err.Error(), "new-secret") || strings.Contains(err.Error(), "old-secret") || !strings.Contains(err.Error(), "REPOWIRE_AUTH_TOKEN=<redacted>") {
			t.Fatalf("viaCLI=%v: error shows a secret or no redaction: %v", viaCLI, err)
		}
		var root struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(homeDir, ".claude.json"))), &root); err != nil {
			t.Fatal(err)
		}
		if !jsonEqual(decode(t, string(root.MCPServers["repowire-channel"])), decode(t, old)) {
			t.Fatalf("viaCLI=%v: entry after a failed replace = %s", viaCLI, root.MCPServers["repowire-channel"])
		}
	}
}

func TestRedactArgvHidesEnvHeaderAndJSONValues(t *testing.T) {
	shown, secrets := service.RedactArgv([]string{"mcp", "add", "-s", "user", "x", "-e", "TOKEN=abc", "-H", "Authorization: Bearer def", "--", "cmd"})
	if strings.Contains(shown, "abc") || strings.Contains(shown, "def") || !strings.Contains(shown, "TOKEN=<redacted>") || len(secrets) != 2 {
		t.Fatalf("shown %q secrets %q", shown, secrets)
	}
	shown, secrets = service.RedactArgv([]string{"mcp", "add-json", "-s", "user", "x", `{"env":{"T":"ghi"}}`})
	if strings.Contains(shown, "ghi") || !strings.Contains(shown, "-s user x") || len(secrets) != 1 {
		t.Fatalf("shown %q secrets %q", shown, secrets)
	}
}

func TestHookFileHoldingNullIsAnEmptyObject(t *testing.T) {
	homeDir, _ := setupHome(t)
	path := filepath.Join(homeDir, "settings.json")
	writeFile(t, path, "null\n")
	changed, err := editJSONHooks(path, func(hooks map[string]any) { replaceHook(hooks, "Stop", hookEntry("repowire hook stop", "", 0)) })
	if err != nil || len(changed) != 1 {
		t.Fatalf("changed %v, %v", changed, err)
	}
	if got := readFile(t, path); !strings.Contains(got, "repowire hook stop") {
		t.Fatalf("settings: %s", got)
	}
}

func TestDuplicateHookKeysAreRefusedNotGuessed(t *testing.T) {
	homeDir, _ := setupHome(t)
	path := filepath.Join(homeDir, "settings.json")
	for name, content := range map[string]string{
		"event": `{"hooks": {"Stop": [{"hooks": [{"command": "mine-first"}]}], "Stop": [{"hooks": [{"command": "mine-second"}]}]}}`,
		"hooks": `{"hooks": {"Stop": []}, "model": "opus", "hooks": {"Stop": [{"hooks": [{"command": "mine"}]}]}}`,
		"shape": `{"hooks": ["not", "an", "object"]}`,
	} {
		writeFile(t, path, content)
		_, err := editJSONHooks(path, func(hooks map[string]any) { replaceHook(hooks, "Stop", hookEntry("repowire hook stop", "", 0)) })
		if err == nil || !strings.Contains(err.Error(), "fix it by hand") {
			t.Fatalf("%s: err = %v", name, err)
		}
		if readFile(t, path) != content {
			t.Fatalf("%s: file changed", name)
		}
	}
}

func TestCodexAppServerOptOutIsReadInEveryTOMLForm(t *testing.T) {
	for name, config := range map[string]string{
		"table":  "[ features ] # mine\ndaemon_auto_start=false # off\n",
		"dotted": "model = \"gpt-5\"\nfeatures.daemon_auto_start = false\n",
		"inline": "features = { hooks = true, daemon_auto_start = false }\n",
	} {
		homeDir, binDir := setupHome(t)
		fakeCodex(t, binDir, "false")
		writeFile(t, filepath.Join(homeDir, ".codex", "config.toml"), config)
		if !codexFeatureTurnedOff(codexAppServerFeature) {
			t.Fatalf("%s: opt-out not seen", name)
		}
		if _, err := installCodex(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if calls := readFile(t, filepath.Join(homeDir, "codex.calls")); strings.Contains(calls, "features enable daemon_auto_start") {
			t.Fatalf("%s: setup overrode the opt-out", name)
		}
	}
}

func TestCodexTablesAreMatchedByMeaningAndKeepTheirComments(t *testing.T) {
	homeDir, binDir := setupHome(t)
	fakeCodex(t, binDir, "true")
	config := "[mcp_servers.repowire]\ncommand = \"" + executable() + "\"\n\n[ mcp_servers.repowire.tools.\"reply\" ] # mine\n# why I set this\napproval_mode = \"ask\"\nother = 1\n"
	path := filepath.Join(homeDir, ".codex", "config.toml")
	writeFile(t, path, config)
	if _, err := installCodex(); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	if err := tomlParses(got); err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, got)
	}
	if strings.Count(got, "reply") != 1 || !strings.Contains(got, "# mine\n# why I set this\napproval_mode = \"approve\"\nother = 1\n") {
		t.Fatalf("config.toml:\n%s", got)
	}
}

func TestOurTableInAnotherFormIsRefusedWithHowToFixIt(t *testing.T) {
	for name, tools := range map[string]string{
		"inline": "tools = { reply = { approval_mode = \"prompt\" } }\n",
		"dotted": "tools.reply.approval_mode = \"prompt\"\n",
	} {
		homeDir, binDir := setupHome(t)
		fakeCodex(t, binDir, "true")
		config := "[mcp_servers.repowire]\ncommand = \"" + executable() + "\"\n" + tools
		path := filepath.Join(homeDir, ".codex", "config.toml")
		writeFile(t, path, config)
		_, err := installCodex()
		if err == nil || !strings.Contains(err.Error(), "rewrite it as a [mcp_servers.repowire.tools.reply] section") {
			t.Fatalf("%s: err = %v", name, err)
		}
		if readFile(t, path) != config {
			t.Fatalf("%s: config.toml changed", name)
		}
	}
}

func TestAHeaderInsideAMultilineStringIsNotEdited(t *testing.T) {
	homeDir, binDir := setupHome(t)
	fakeCodex(t, binDir, "true")
	// The line editor reads the string's [..] line as our table and would set
	// approval_mode inside the user's string: still valid TOML, wrong value.
	config := "[mcp_servers.repowire]\ncommand = \"" + executable() + "\"\n\n[notes]\ntext = \"\"\"\n[mcp_servers.repowire.tools.reply]\n\"\"\"\n"
	path := filepath.Join(homeDir, ".codex", "config.toml")
	writeFile(t, path, config)
	if err := tomlParses(config); err != nil {
		t.Fatalf("seed does not parse: %v", err)
	}
	_, err := installCodex()
	if err == nil || !strings.Contains(err.Error(), "would change more than its own keys") {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, path) != config {
		t.Fatal("config.toml changed")
	}
}

func TestAnAddThatTimedOutAfterWritingIsNotRolledBack(t *testing.T) {
	homeDir, binDir := setupHome(t)
	fakeClaude(t, homeDir, binDir)
	// This claude writes the new entry, then fails, as an add cut off by the
	// timeout after its write would.
	script := strings.Replace(readFile(t, filepath.Join(binDir, "claude")), `cp "$HOME/claude-after-add.json" "$HOME/.claude.json" ;;`, `cp "$HOME/claude-after-add.json" "$HOME/.claude.json"; exit 1 ;;`, 1)
	writeFile(t, filepath.Join(binDir, "claude"), script)
	writeFile(t, filepath.Join(homeDir, ".claude.json"), `{"mcpServers": {"repowire": {"type": "stdio", "command": "/old/repowire", "args": ["mcp"]}}}`)
	if _, err := installClaude(); err != nil {
		t.Fatalf("an add whose entry landed reported %v", err)
	}
	if current := claudeUserMCP("repowire"); current["command"] != executable() {
		t.Fatalf("entry = %v", current)
	}
	if calls := readFile(t, filepath.Join(homeDir, "claude.calls")); strings.Contains(calls, "add-json") {
		t.Fatalf("the new entry was rolled back:\n%s", calls)
	}
}

func decode(t *testing.T, raw string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

// The channel server reads the daemon token itself, so setup registers it
// with no env: the token is in neither the add's command line nor
// ~/.claude.json, and an entry from before that held it is replaced (#1026).
func TestChannelEntryCarriesNoToken(t *testing.T) {
	homeDir, binDir := setupHome(t)
	writeFile(t, filepath.Join(homeDir, "config.yaml"), "daemon:\n  auth_token: config-secret\n")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$HOME/claude.calls"
case "$1 $2" in
"mcp remove") printf '{"mcpServers": {}}\n' > "$HOME/.claude.json" ;;
"mcp add") for last; do :; done
  printf '{"mcpServers": {"repowire-channel": {"type": "stdio", "command": "bun", "args": ["%s"]}}}\n' "$last" > "$HOME/.claude.json" ;;
esac
exit 0
`
	writeFile(t, filepath.Join(binDir, "claude"), script)
	if err := os.Chmod(filepath.Join(binDir, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(homeDir, "channel")
	old := `{"command": "bun", "args": ["` + filepath.Join(dir, "server.ts") + `"], "env": {"REPOWIRE_AUTH_TOKEN": "old-secret"}}`
	writeFile(t, filepath.Join(homeDir, ".claude.json"), `{"mcpServers": {"repowire-channel": `+old+`}}`)

	spec := channelMCPSpec(dir)
	if len(spec.Env) != 0 {
		t.Fatalf("channel spec env = %v", spec.Env)
	}
	added, err := ensureClaudeMCP(spec)
	if err != nil || !added {
		t.Fatalf("ensureClaudeMCP = %v, %v; want the token-holding entry replaced", added, err)
	}
	calls := readFile(t, filepath.Join(homeDir, "claude.calls"))
	stored := readFile(t, filepath.Join(homeDir, ".claude.json"))
	for _, secret := range []string{"config-secret", "old-secret", "REPOWIRE_AUTH_TOKEN", " -e "} {
		if strings.Contains(calls, secret) || strings.Contains(stored, secret) {
			t.Fatalf("%q in the claude calls or ~/.claude.json:\n%s\n%s", secret, calls, stored)
		}
	}
	if again, err := ensureClaudeMCP(channelMCPSpec(dir)); err != nil || again {
		t.Fatalf("second setup = %v, %v; want no change", again, err)
	}
}
