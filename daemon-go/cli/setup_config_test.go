package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupHome isolates HOME, PATH and the Repowire config for an install test.
func setupHome(t *testing.T) (homeDir, binDir string) {
	t.Helper()
	homeDir = t.TempDir()
	binDir = filepath.Join(homeDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	// The fakes need the system tools; no real claude or codex lives there.
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(homeDir, "config.yaml"))
	return homeDir, binDir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// fakeClaude logs its arguments, and on `mcp add` writes the ~/.claude.json
// Claude Code would: the user-scope repowire server setup asks for.
func fakeClaude(t *testing.T, homeDir, binDir string) {
	t.Helper()
	entry, _ := json.Marshal(map[string]any{"type": "stdio", "command": executable(), "args": []string{"mcp"}, "env": map[string]string{"REPOWIRE_BACKEND": "claude-code"}})
	writeFile(t, filepath.Join(homeDir, "claude-after-add.json"), `{"numStartups": 3, "mcpServers": {"repowire": `+string(entry)+`}}`)
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/claude.calls\"\ncase \"$1 $2\" in\n" +
		"\"--version \") echo '2.1.300 (Claude Code)' ;;\n" +
		"\"mcp add\") cp \"$HOME/claude-after-add.json\" \"$HOME/.claude.json\" ;;\nesac\nexit 0\n"
	writeFile(t, filepath.Join(binDir, "claude"), script)
	if err := os.Chmod(filepath.Join(binDir, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// fakeCodex logs its arguments and keeps its App Server feature and the
// repowire MCP server in ~/.codex/config.toml, as Codex does. state is the
// feature's default: "true", "false", or "" for a Codex without it.
func fakeCodex(t *testing.T, binDir, state string) {
	t.Helper()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$HOME/codex.calls"
cfg="$HOME/.codex/config.toml"
case "$1 $2" in
"features list")
  [ -z "STATE" ] && exit 0
  state=STATE
  grep -q '^daemon_auto_start = true' "$cfg" 2>/dev/null && state=true
  grep -q '^daemon_auto_start = false' "$cfg" 2>/dev/null && state=false
  echo "daemon_auto_start                        stable             $state" ;;
"features enable") mkdir -p "$HOME/.codex"; printf '\n[features]\n%s = true\n' "$3" >> "$cfg" ;;
"mcp get") grep -q '^\[mcp_servers.repowire\]' "$cfg" 2>/dev/null || exit 1
  printf '{"transport":{"type":"stdio","command":"%s","args":["mcp"],"env":{"REPOWIRE_BACKEND":"codex"}}}\n' "EXE" ;;
"mcp add") mkdir -p "$HOME/.codex"; printf '\n[mcp_servers.repowire]\ncommand = "EXE"\n' >> "$cfg" ;;
esac
exit 0
`
	script = strings.NewReplacer("STATE", state, "EXE", executable()).Replace(script)
	writeFile(t, filepath.Join(binDir, "codex"), script)
	if err := os.Chmod(filepath.Join(binDir, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestInstallClaudeEditsHooksInPlaceAndRegistersThroughItsCLI(t *testing.T) {
	homeDir, binDir := setupHome(t)
	fakeClaude(t, homeDir, binDir)
	settingsPath := filepath.Join(homeDir, ".claude", "settings.json")
	// Claude Code's own order and formatting, a user hook, and a stale
	// Repowire entry ahead of it.
	seed := "{\n  \"model\": \"opus\",\n  \"permissions\": {\"allow\": [\"Bash(ls)\"]},\n  \"hooks\": {\n    \"Stop\": [\n      {\"hooks\": [{\"type\": \"command\", \"command\": \"repowire hook stop --old\"}]},\n      {\"hooks\": [{\"type\": \"command\", \"command\": \"my-stop\"}]}\n    ]\n  },\n  \"alwaysThinkingEnabled\": true\n}\n"
	writeFile(t, settingsPath, seed)

	changes, err := installClaude()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(changes, ";"), "MCP server registered") {
		t.Fatalf("changes = %v", changes)
	}
	settings := readFile(t, settingsPath)
	if !strings.HasPrefix(settings, "{\n  \"model\": \"opus\",\n  \"permissions\": {\"allow\": [\"Bash(ls)\"]},\n  \"hooks\": {") || !strings.HasSuffix(settings, "  \"alwaysThinkingEnabled\": true\n}\n") {
		t.Fatalf("keys outside hooks were rewritten:\n%s", settings)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(settings), &data); err != nil {
		t.Fatal(err)
	}
	stop := data["hooks"].(map[string]any)["Stop"].([]any)
	if len(stop) != 2 || !strings.Contains(fmtJSON(stop[0]), "hook stop\"") || strings.Contains(settings, "--old") || !strings.Contains(fmtJSON(stop[1]), "my-stop") {
		t.Fatalf("Repowire's Stop hook was not replaced where it was: %s", fmtJSON(stop))
	}
	calls := readFile(t, filepath.Join(homeDir, "claude.calls"))
	if !strings.Contains(calls, "mcp add -s user repowire -e REPOWIRE_BACKEND=claude-code -- "+executable()+" mcp\n") {
		t.Fatalf("claude mcp add not called as expected:\n%s", calls)
	}
	if strings.Contains(calls, "mcp remove") {
		t.Fatalf("nothing to remove, yet:\n%s", calls)
	}

	// A second run finds everything current and writes nothing.
	info, _ := os.Stat(settingsPath)
	changes, err = installClaude()
	if err != nil || len(changes) != 0 {
		t.Fatalf("second run changed %v, %v", changes, err)
	}
	again, _ := os.Stat(settingsPath)
	if !again.ModTime().Equal(info.ModTime()) || readFile(t, settingsPath) != settings {
		t.Fatal("an unchanged install rewrote settings.json")
	}
	if strings.Count(readFile(t, filepath.Join(homeDir, "claude.calls")), "mcp add") != 1 {
		t.Fatal("an unchanged install re-registered the MCP server")
	}
}

func TestInstallClaudeReplacesAStaleMCPServer(t *testing.T) {
	homeDir, binDir := setupHome(t)
	fakeClaude(t, homeDir, binDir)
	writeFile(t, filepath.Join(homeDir, ".claude.json"), `{"mcpServers": {"repowire": {"type": "stdio", "command": "/old/repowire", "args": ["mcp"]}}}`)
	if _, err := installClaude(); err != nil {
		t.Fatal(err)
	}
	calls := readFile(t, filepath.Join(homeDir, "claude.calls"))
	remove, add := strings.Index(calls, "mcp remove -s user repowire\n"), strings.Index(calls, "mcp add -s user repowire")
	if remove < 0 || add < remove {
		t.Fatalf("stale server not removed before the add:\n%s", calls)
	}
}

func TestSetupTurnsOnTheCodexAppServer(t *testing.T) {
	homeDir, binDir := setupHome(t)
	fakeCodex(t, binDir, "false")
	writeFile(t, filepath.Join(homeDir, ".codex", "hooks.json"), `{"hooks":{"Stop":[{"hooks":[{"command":"repowire hook stop --backend=codex"}]},{"hooks":[{"command":"keep-stop"}]}]}}`)
	if hint := codexHooksOnlyHint(); !strings.Contains(hint, "repowire setup") {
		t.Fatalf("hint before setup = %q", hint)
	}
	changes, err := installCodex()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(changes, ";"), "App Server turned on") {
		t.Fatalf("changes = %v", changes)
	}
	if calls := readFile(t, filepath.Join(homeDir, "codex.calls")); !strings.Contains(calls, "features enable daemon_auto_start") || !strings.Contains(calls, "mcp add repowire --env REPOWIRE_BACKEND=codex -- "+executable()+" mcp") {
		t.Fatalf("codex calls:\n%s", calls)
	}
	hooks := readFile(t, filepath.Join(homeDir, ".codex", "hooks.json"))
	if strings.Contains(hooks, "repowire hook") || !strings.Contains(hooks, "keep-stop") {
		t.Fatalf("App Server Codex keeps a Repowire hook or lost the user's: %s", hooks)
	}
	if hint := codexHooksOnlyHint(); hint != "" {
		t.Fatalf("hint after setup = %q", hint)
	}
	// Current now: a second run changes nothing.
	if changes, err := installCodex(); err != nil || len(changes) != 0 {
		t.Fatalf("second run changed %v, %v", changes, err)
	}
}

func TestSetupKeepsACodexAppServerTheUserTurnedOff(t *testing.T) {
	homeDir, binDir := setupHome(t)
	fakeCodex(t, binDir, "true")
	writeFile(t, filepath.Join(homeDir, ".codex", "config.toml"), "# mine\n[features]\ndaemon_auto_start = false\n")
	changes, err := installCodex()
	if err != nil {
		t.Fatal(err)
	}
	if calls := readFile(t, filepath.Join(homeDir, "codex.calls")); strings.Contains(calls, "features enable") {
		t.Fatalf("setup overrode the user's choice:\n%s", calls)
	}
	hooks := readFile(t, filepath.Join(homeDir, ".codex", "hooks.json"))
	if !strings.Contains(hooks, "hook stop --backend=codex") {
		t.Fatalf("hooks-only Codex has no Stop hook (changes %v): %s", changes, hooks)
	}
	config := readFile(t, filepath.Join(homeDir, ".codex", "config.toml"))
	if !strings.HasPrefix(config, "# mine\n[features]\nhooks = true\ndaemon_auto_start = false\n") || !strings.Contains(config, "trusted_hash") {
		t.Fatalf("config.toml:\n%s", config)
	}
	if hint := codexHooksOnlyHint(); !strings.Contains(hint, "codex features enable daemon_auto_start") {
		t.Fatalf("hint = %q", hint)
	}
	// Hook positions, and so their trust keys, hold across runs.
	if changes, err := installCodex(); err != nil || len(changes) != 0 {
		t.Fatalf("second run changed %v, %v", changes, err)
	}
}

func TestCodexWithoutTheAppServerFeatureSaysToUpgrade(t *testing.T) {
	_, binDir := setupHome(t)
	fakeCodex(t, binDir, "")
	if hint := codexHooksOnlyHint(); !strings.Contains(hint, "upgrade Codex") {
		t.Fatalf("hint = %q", hint)
	}
}

func TestRetiredRuntimeCleanupWritesNothingWhenNothingIsThere(t *testing.T) {
	homeDir, _ := setupHome(t)
	if err := cleanupRetiredRuntimeIntegrations(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(homeDir, ".gemini")); !os.IsNotExist(err) {
		t.Fatalf("cleanup created Gemini config: %v", err)
	}
	settings := filepath.Join(homeDir, ".gemini", "settings.json")
	writeFile(t, settings, "{\n  \"theme\": \"dark\",\n  \"mcpServers\": {\"repowire\": {}, \"x\": {}},\n  \"hooks\": {\"AfterAgent\": [{\"hooks\": [{\"command\": \"repowire hook\"}]}]}\n}\n")
	if err := cleanupRetiredRuntimeIntegrations(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, settings); strings.Contains(got, "repowire") || !strings.HasPrefix(got, "{\n  \"theme\": \"dark\",") || !strings.Contains(got, `"x": {}`) {
		t.Fatalf("Gemini settings:\n%s", got)
	}
}

func TestUninstallClaudeWithoutClaudeEditsInPlace(t *testing.T) {
	homeDir, _ := setupHome(t)
	root := filepath.Join(homeDir, ".claude.json")
	writeFile(t, root, "{\n  \"numStartups\": 3,\n  \"mcpServers\": {\"repowire\": {\"command\": \"x\"}, \"other\": {\"command\": \"y\"}}\n}\n")
	if err := uninstallClaude(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root); strings.Contains(got, "repowire") || !strings.HasPrefix(got, "{\n  \"numStartups\": 3,") || !strings.Contains(got, "other") {
		t.Fatalf(".claude.json:\n%s", got)
	}
}

func fmtJSON(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
