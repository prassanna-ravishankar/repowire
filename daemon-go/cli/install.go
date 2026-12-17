package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/hub"
	"github.com/repowire/repowire/daemon-go/internal/fsutil"
	"github.com/repowire/repowire/daemon-go/internal/hostid"
	"github.com/repowire/repowire/daemon-go/logfile"
	"github.com/repowire/repowire/daemon-go/mobile"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relayserver"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
	"github.com/repowire/repowire/daemon-go/tmuxcmd"
)

var execLookPath = exec.LookPath

var claudeDefaultSpawnCommand = service.DefaultSpawnCommands[proto.AgentClaudeCode]

const claudeChannelOptIn = "--dangerously-load-development-channels " + service.ClaudeChannelServer

//go:embed assets/opencode.ts
var opencodePlugin string

//go:embed assets/pi.ts
var piPlugin string

//go:embed assets/channel/server.ts
var channelServer string

//go:embed assets/channel/daemon-session.ts
var channelDaemonSession string

//go:embed assets/channel/package.json
var channelPackage string

//go:embed assets/channel/bun.lock
var channelLock string

//go:embed all:assets/orchestrator
var orchestratorAssets embed.FS

func runSetup(argv []string) int {
	a := parse(argv, "git-hooks", "relay", "http-mcp", "no-service", "non-interactive", "experimental-channels", "update-checks", hostid.NewMachine, hostid.ReplaceMachine)
	if len(a.pos) > 0 {
		return usage("setup [--git-hooks] [--relay] [--experimental-channels] [--http-mcp] [--update-checks|--no-update-checks] [--no-service] [--non-interactive] [--new-machine|--replace-machine [--db PATH]]")
	}
	allowed := map[string]bool{"git-hooks": true, "relay": true, "http-mcp": true, "no-service": true, "non-interactive": true, "experimental-channels": true, "update-checks": true, hostid.NewMachine: true, hostid.ReplaceMachine: true, "db": true}
	for name := range a.flags {
		if !allowed[name] {
			return fatal(fmt.Errorf("unknown setup option --%s", name))
		}
	}
	adopting := a.bool(hostid.NewMachine) || a.bool(hostid.ReplaceMachine)
	db, dbGiven := a.flags["db"]
	if dbGiven && (!adopting || db[len(db)-1] == "true" || strings.TrimSpace(db[len(db)-1]) == "") {
		return usage("setup --new-machine|--replace-machine --db PATH")
	}
	if adopting {
		if a.bool(hostid.NewMachine) && a.bool(hostid.ReplaceMachine) {
			return usage("setup --new-machine | --replace-machine")
		}
		mode := hostid.NewMachine
		if a.bool(hostid.ReplaceMachine) {
			mode = hostid.ReplaceMachine
		}
		return adoptThisMachine(mode, a.string("db", state.DefaultPath()))
	}
	if a.bool("git-hooks") {
		if err := installGitHook(); err != nil {
			return fatal(err)
		}
		fmt.Println("installed repository prepare-commit-msg hook")
		return 0
	}
	if err := enableDaemonMCP(a.bool("relay")); err != nil {
		return fatal(err)
	}
	if _, configured := a.flags["update-checks"]; configured {
		if err := setUpdateChecks(a.bool("update-checks")); err != nil {
			return fatal(err)
		}
	}
	if err := cleanupRetiredRuntimeIntegrations(); err != nil {
		fmt.Fprintln(os.Stderr, "repowire: retired runtime cleanup:", err)
	}
	installed := 0
	for _, runtimeName := range []string{"claude-code", "codex", "opencode", "pi"} {
		if runtimeAvailable(runtimeName) {
			if changes, err := installRuntime(runtimeName); err != nil {
				fmt.Fprintf(os.Stderr, "repowire: %s setup: %v\n", runtimeName, err)
			} else {
				printChanges(runtimeName, changes)
				installed++
			}
		}
	}
	if a.bool("experimental-channels") && runtimeAvailable("claude-code") {
		if changes, err := installChannel(); err != nil {
			fmt.Fprintln(os.Stderr, "repowire: channel setup failed; full hooks remain installed:", err)
		} else {
			printChanges("claude-code channel", changes)
		}
	} else if !a.bool("experimental-channels") {
		if err := disableChannel(); err != nil {
			fmt.Fprintln(os.Stderr, "repowire: disable channel transport:", err)
		}
	}
	if installed == 0 {
		fmt.Println("no supported agent runtimes detected; daemon/MCP configured")
	}
	if err := installTmuxLifecycle(); err != nil {
		fmt.Fprintln(os.Stderr, "repowire: tmux lifecycle hooks:", err)
	}
	if !a.bool("no-service") {
		if err := installService(); err != nil {
			return fatal(err)
		}
	}
	if hint := orchestratorDriftHint(); hint != "" {
		fmt.Println(hint)
	}
	return 0
}

// adoptThisMachine settles a state directory copied from another machine
// (#1407): it leaves the request beside the database at dbPath for that
// database's daemon, which applies it at its next start (it is the
// database's only writer). The request is bound to this machine and to the
// install dbPath holds now, read without writing. The service is restarted
// only when its own definition says it serves dbPath.
func adoptThisMachine(mode, dbPath string) int {
	install, err := installID(dbPath)
	if err != nil {
		return fatal(err)
	}
	if err := hostid.WriteAdopt(dbPath, mode, install); err != nil {
		if errors.Is(err, hostid.ErrUnavailable) {
			fmt.Println("this machine's id cannot be read, so its daemon does not guard against a copied state directory and there is nothing to settle; a copy here needs a fresh state directory")
			return 0
		}
		return fatal(err)
	}
	if mode == hostid.NewMachine {
		fmt.Println("this machine becomes its own install on its daemon's next start; the relay sees a new machine")
		fmt.Println("give it a name of its own (its hostname, or daemon.machine_name in config.yaml): under the same name as another machine the relay can take it for that machine")
		if cfg, err := config.Load(); err == nil && strings.TrimSpace(cfg.Daemon.MachineName) != "" {
			fmt.Printf("config.yaml sets daemon.machine_name: %s, probably copied with the state directory\n", cfg.Daemon.MachineName)
		}
	} else {
		fmt.Println("this machine takes over the install it was copied from on its daemon's next start; stop the daemon on the old machine")
	}
	served, known := serviceStateDB()
	switch {
	case !known:
		fmt.Printf("the service's database could not be confirmed, so nothing was restarted: restart the daemon that serves %s to apply it (repowire daemon restart, if that is the service)\n", dbPath)
		return 0
	case !sameDB(served, dbPath):
		fmt.Printf("the service serves %s, so it was not restarted: restart the daemon that serves %s to apply it\n", served, dbPath)
		return 0
	}
	if err := restartService(); err != nil {
		fmt.Fprintln(os.Stderr, "repowire: restart the daemon to apply it (repowire daemon restart):", err)
		return 1
	}
	fmt.Println("daemon restarted; check the relay link with: repowire status --check")
	return 0
}

// installID is the install id the database at dbPath holds, read without
// writing, beside its running daemon.
func installID(dbPath string) (string, error) {
	store, err := state.OpenReadOnly(dbPath)
	if err != nil {
		return "", fmt.Errorf("no state database to settle at %s: %w", dbPath, err)
	}
	defer func() { _ = store.Close() }()
	id, err := store.InstallID(context.Background())
	if err == nil && id == "" {
		err = fmt.Errorf("%s has no install id yet, so it is not a copy to settle", dbPath)
	}
	return id, err
}

func runtimeAvailable(name string) bool {
	binary := map[string]string{"claude-code": "claude", "codex": "codex", "opencode": "opencode", "pi": "pi"}[name]
	if binary == "" {
		return false
	}
	_, err := exec.LookPath(binary)
	return err == nil
}

func enableDaemonMCP(relay bool) error {
	path := config.Path()
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := yaml.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	}
	daemon := mapChild(data, "daemon")
	mcp := mapChild(daemon, "mcp_http")
	mcp["enabled"] = true
	mcp["bind"] = "localhost-only"
	mcp["require_auth"] = true
	if value, _ := daemon["auth_token"].(string); value == "" {
		daemon["auth_token"] = randomToken()
	}
	commands := mapChild(mapChild(daemon, "spawn"), "commands")
	// Retired keys. antigravity is a backend again (over ACP), so a user's
	// entry for it stays.
	for _, backend := range []string{"gemini", "agy"} {
		delete(commands, backend)
	}
	for backend, command := range service.DefaultSpawnCommands {
		if _, exists := commands[string(backend)]; exists {
			continue
		}
		if _, err := execLookPath(strings.Fields(command)[0]); err == nil {
			commands[string(backend)] = command
		}
	}
	if relay {
		relayConfig := mapChild(data, "relay")
		relayConfig["enabled"] = true
		if value, _ := relayConfig["api_key"].(string); value == "" {
			relayConfig["api_key"] = "rw_" + randomToken()
		}
	}
	// The old default relay URL never reached the relay (#1067). Dropping it
	// lets the current default apply, so a config that never chose a relay
	// keeps following the default.
	if relayConfig, ok := data["relay"].(map[string]any); ok {
		if value, _ := relayConfig["url"].(string); config.IsLegacyRelayURL(value) {
			delete(relayConfig, "url")
		}
	}
	raw, err := yaml.Marshal(data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func setUpdateChecks(enabled bool) error {
	path := config.Path()
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := yaml.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	}
	mapChild(data, "updates")["check_enabled"] = enabled
	raw, err := yaml.Marshal(data)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func randomToken() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
func executable() string {
	path, err := os.Executable()
	if err != nil {
		return "repowire"
	}
	return stableExecutable(path)
}

func stableExecutable(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	// A launcher that the next install repoints keeps hooks and services on
	// the current version: Homebrew's bin/repowire, or install.sh's
	// $REPOWIRE_BIN_DIR/repowire (default ~/.local/bin) over the versioned
	// ~/.local/share/repowire/<version>/repowire.
	var launchers []string
	if index := strings.Index(filepath.ToSlash(resolved), "/Cellar/repowire/"); index >= 0 {
		launchers = append(launchers, filepath.FromSlash(filepath.ToSlash(resolved)[:index]+"/bin/repowire"))
	}
	if dir := os.Getenv("REPOWIRE_BIN_DIR"); dir != "" {
		launchers = append(launchers, filepath.Join(dir, "repowire"))
	}
	launchers = append(launchers, home(".local", "bin", "repowire"))
	for _, launcher := range launchers {
		if target, err := filepath.EvalSymlinks(launcher); err == nil && target == resolved {
			if dir, err := filepath.EvalSymlinks(filepath.Dir(launcher)); err == nil {
				return filepath.Join(dir, filepath.Base(launcher))
			}
			return launcher
		}
	}
	return resolved
}

// hookBinary is the binary the installed Claude Code Stop hook runs ("" when
// there is none), parsed from its leading quoted path.
func hookBinary(settings map[string]any) string {
	hooks, _ := settings["hooks"].(map[string]any)
	entries, _ := hooks["Stop"].([]any)
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		items, _ := entry["hooks"].([]any)
		for _, item := range items {
			handler, _ := item.(map[string]any)
			command, _ := handler["command"].(string)
			if quoted, err := strconv.QuotedPrefix(command); err == nil && strings.HasSuffix(command, " hook stop") {
				if path, err := strconv.Unquote(quoted); err == nil {
					return path
				}
			}
		}
	}
	return ""
}
func homebrewCellarPath(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "/Cellar/repowire/")
}
func hookCommand(args string) string { return strconv.Quote(executable()) + " " + args }

// PreToolUse only handles approvals; Git owns commit-message hooks.
func preToolUseMatcher(cfg config.Config) string {
	return strings.Join(cfg.Approvals.Tools, "|")
}

// installRuntime installs name's integration and returns what it changed,
// nothing when it was already current.
func installRuntime(name string) ([]string, error) {
	switch name {
	case "claude-code":
		return installClaude()
	case "codex":
		return installCodex()
	case "opencode":
		changes, err := installPluginAsset("opencode", home(".config", "opencode", "plugins", "repowire.ts"))
		if err != nil {
			return nil, err
		}
		return changes, removeIfExists(home(".opencode", "plugin", "repowire.ts"))
	case "pi":
		return installPluginAsset("pi", home(".pi", "agent", "extensions", "repowire.ts"))
	default:
		return nil, fmt.Errorf("unknown runtime %s", name)
	}
}

// printChanges says what setup changed for name, or that it was current.
func printChanges(name string, changes []string) {
	if len(changes) == 0 {
		fmt.Printf("%s: up to date\n", name)
		return
	}
	fmt.Printf("%s: %s\n", name, strings.Join(changes, "; "))
}
func uninstallRuntime(name string) error {
	switch name {
	case "claude-code":
		return uninstallClaude()
	case "codex":
		return uninstallCodex()
	case "opencode":
		if err := removeIfExists(home(".config", "opencode", "plugins", "repowire.ts")); err != nil {
			return err
		}
		return removeIfExists(home(".opencode", "plugin", "repowire.ts"))
	case "pi":
		return removeIfExists(home(".pi", "agent", "extensions", "repowire.ts"))
	default:
		return nil
	}
}

func installClaude() ([]string, error) {
	versionOutput, err := exec.Command("claude", "--version").Output()
	if err != nil || !claudeInboxVersionSupported(string(versionOutput)) {
		return nil, errors.New("Claude Code 2.1.224 or newer is required for native inbox delivery")
	}
	entries := map[string]map[string]any{
		"Stop": hookEntry(hookCommand("hook stop"), "", 0), "StopFailure": hookEntry(hookCommand("hook stop"), "", 0),
		"SessionStart": hookEntry(hookCommand("hook session"), "", 0), "SessionEnd": hookEntry(hookCommand("hook session"), "", 0),
		"UserPromptSubmit": hookEntry(hookCommand("hook prompt"), "", 0), "Notification": hookEntry(hookCommand("hook notification"), "idle_prompt", 0),
	}
	cfg, _ := config.Load()
	matcher := preToolUseMatcher(cfg)
	if matcher != "" {
		entries["PreToolUse"] = hookEntry(hookCommand("hook pretooluse"), matcher, 60)
	}
	events, err := editJSONHooks(home(".claude", "settings.json"), func(hooks map[string]any) {
		if matcher == "" {
			removeRepowireEntries(hooks, "PreToolUse")
		}
		for event, entry := range entries {
			replaceHook(hooks, event, entry)
		}
	})
	if err != nil {
		return nil, err
	}
	var changes []string
	if len(events) > 0 {
		changes = append(changes, "hooks updated: "+strings.Join(events, ", "))
	}
	command := executable()
	added, err := ensureClaudeMCP(service.MCPServerSpec{Name: "repowire", Type: "stdio", Command: &command, Args: []string{"mcp"}, Env: map[string]string{"REPOWIRE_BACKEND": "claude-code"}})
	if err != nil {
		return changes, err
	}
	if added {
		changes = append(changes, "MCP server registered (claude mcp add)")
	}
	return changes, nil
}

func claudeInboxVersionSupported(output string) bool {
	fields := strings.Fields(output)
	return len(fields) > 0 && versionAtLeast(fields[0], 2, 1, 224)
}

// channelMCPSpec is the repowire-channel MCP entry: bun running the channel
// server, with no env. The server reads the daemon token from the daemon's
// config itself, so the token is in neither a command line nor
// ~/.claude.json (#1026); re-running setup replaces an entry that held it.
func channelMCPSpec(dir string) service.MCPServerSpec {
	return service.MCPServerSpec{Name: "repowire-channel", Type: "stdio", Command: stringPtr("bun"), Args: []string{filepath.Join(dir, "server.ts")}}
}

func installChannel() ([]string, error) {
	if _, err := exec.LookPath("bun"); err != nil {
		return nil, fmt.Errorf("bun runtime not found")
	}
	versionOutput, err := exec.Command("claude", "--version").Output()
	if err != nil || !versionAtLeast(strings.Fields(string(versionOutput))[0], 2, 1, 80) {
		return nil, fmt.Errorf("Claude Code 2.1.80+ is required")
	}
	if err := validateClaudeChannelSpawnCommand(); err != nil {
		return nil, err
	}
	dir := home(".repowire", "channel")
	for name, content := range map[string]string{
		"server.ts":         channelServer,
		"daemon-session.ts": channelDaemonSession,
		"package.json":      channelPackage,
		"bun.lock":          channelLock,
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bun", "install")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("bun install: %s", strings.TrimSpace(string(output)))
	}

	var changes []string
	added, err := ensureClaudeMCP(channelMCPSpec(dir))
	if err != nil {
		return nil, err
	}
	if added {
		changes = append(changes, "channel MCP server registered (claude mcp add)")
	}
	if err := setClaudeChannelSpawnOptIn(true); err != nil {
		return changes, err
	}

	// Channel mode still keeps Stop/StopFailure for dashboard chat turns, but
	// registration and inbound delivery are owned by the channel server.
	events, err := editJSONHooks(home(".claude", "settings.json"), func(hooks map[string]any) {
		for _, event := range []string{"SessionStart", "SessionEnd", "UserPromptSubmit", "Notification", "PreToolUse"} {
			removeRepowireEntries(hooks, event)
		}
	})
	if len(events) > 0 {
		changes = append(changes, "hooks removed: "+strings.Join(events, ", "))
	}
	return changes, err
}

func disableChannel() error {
	if _, err := removeClaudeMCP("repowire-channel"); err != nil {
		return err
	}
	return setClaudeChannelSpawnOptIn(false)
}

func stringPtr(value string) *string { return &value }

func validateClaudeChannelSpawnCommand() error {
	command, err := claudeSpawnCommand()
	if err != nil || command == "" || command == claudeDefaultSpawnCommand || strings.Contains(command, claudeChannelOptIn) {
		return err
	}
	return fmt.Errorf("custom daemon.spawn.commands.claude-code must include %q for experimental channel delivery", claudeChannelOptIn)
}

func claudeSpawnCommand() (string, error) {
	data := map[string]any{}
	if raw, err := os.ReadFile(config.Path()); err == nil {
		if err := yaml.Unmarshal(raw, &data); err != nil {
			return "", fmt.Errorf("parse %s: %w", config.Path(), err)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	commands := mapChild(mapChild(mapChild(data, "daemon"), "spawn"), "commands")
	command, _ := commands["claude-code"].(string)
	return strings.TrimSpace(command), nil
}

func setClaudeChannelSpawnOptIn(enabled bool) error {
	path := config.Path()
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := yaml.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	commands := mapChild(mapChild(mapChild(data, "daemon"), "spawn"), "commands")
	command, _ := commands["claude-code"].(string)
	command = strings.TrimSpace(command)
	if enabled {
		if command == "" {
			command = claudeDefaultSpawnCommand
		}
		if !strings.Contains(command, claudeChannelOptIn) {
			command += " " + claudeChannelOptIn
		}
	} else {
		command = strings.TrimSpace(strings.TrimSuffix(command, " "+claudeChannelOptIn))
	}
	if command != "" {
		commands["claude-code"] = command
	}
	raw, err := yaml.Marshal(data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func versionAtLeast(value string, want ...int) bool {
	parts := strings.Split(value, ".")
	for index, expected := range want {
		actual := versionPart(parts, index)
		if actual != expected {
			return actual > expected
		}
	}
	return true
}

func uninstallClaude() error {
	if _, err := editJSONHooks(home(".claude", "settings.json"), removeRepowireHooks("Stop", "StopFailure", "SessionStart", "SessionEnd", "UserPromptSubmit", "Notification", "PreToolUse")); err != nil {
		return err
	}
	for _, name := range []string{"repowire", "repowire-channel"} {
		if _, err := removeClaudeMCP(name); err != nil {
			return err
		}
	}
	return nil
}

func installCodex() ([]string, error) {
	var changes []string
	nativeThreads, turnedOn, err := ensureCodexAppServer()
	if err != nil {
		return nil, err
	}
	if turnedOn {
		changes = append(changes, "App Server turned on (codex features enable daemon_auto_start); restart open Codex sessions to give them a native inbox")
	}
	hooksPath := home(".codex", "hooks.json")
	specs := map[string][]string{"SessionStart": {"hook session --backend=codex", "startup|resume|clear"}, "Stop": {"hook stop --backend=codex", ""}, "UserPromptSubmit": {"hook prompt --backend=codex", ""}}
	var hooks map[string]any
	events, err := editJSONHooks(hooksPath, func(current map[string]any) {
		hooks = current
		// App Server threads register, report and get their mail through
		// the bridge, and open questions are reminded by mail: no hook is
		// needed. Hooks-only Codex keeps all three; its Stop delivers its
		// queued mail.
		for event, spec := range specs {
			if nativeThreads {
				removeRepowireEntries(current, event)
			} else {
				replaceHook(current, event, hookEntry(hookCommand(spec[0]), spec[1], 0))
			}
		}
		removeRepowireEntries(current, "SessionEnd")
	})
	if err != nil {
		return nil, err
	}
	if len(events) > 0 {
		changes = append(changes, "hooks updated: "+strings.Join(events, ", "))
	}
	added, err := ensureCodexMCP(executable(), []string{"mcp"}, map[string]string{"REPOWIRE_BACKEND": "codex"})
	if err != nil {
		return changes, err
	}
	if added {
		changes = append(changes, "MCP server registered (codex mcp add, which rewrites the whole repowire entry, comments in it included)")
	}
	configPath := home(".codex", "config.toml")
	raw, err := os.ReadFile(configPath)
	if err != nil && !os.IsNotExist(err) {
		return changes, err
	}
	if !nativeThreads {
		note, err := ensureCodexHooksFeature()
		if err != nil {
			return changes, err
		}
		if note != "" {
			changes = append(changes, note)
		}
		// codex features enable writes config.toml itself.
		if raw, err = os.ReadFile(configPath); err != nil && !os.IsNotExist(err) {
			return changes, err
		}
	}
	content := string(raw)
	var tomlChanges []tomlChange
	// Replying to, handing on and reading one's own messages are the mesh's
	// housekeeping; an approval prompt on each would stall a peer.
	for _, tool := range []string{"reply", "forward", "inbox", "read"} {
		change := tomlChange{table: []string{"mcp_servers", "repowire", "tools", tool}, kv: []tomlKV{{"approval_mode", `"approve"`}}}
		content = setTomlKeys(content, change.table, change.kv)
		tomlChanges = append(tomlChanges, change)
	}
	for event, spec := range specs {
		if nativeThreads {
			continue
		}
		entries, _ := hooks[event].([]any)
		for groupIndex, raw := range entries {
			entry, _ := raw.(map[string]any)
			if !isRepowireHook(entry) {
				continue
			}
			handlers, _ := entry["hooks"].([]any)
			for handlerIndex, hraw := range handlers {
				handler, _ := hraw.(map[string]any)
				command, _ := handler["command"].(string)
				key := fmt.Sprintf("%s:%s:%d:%d", hooksPath, map[string]string{"SessionStart": "session_start", "Stop": "stop", "UserPromptSubmit": "user_prompt_submit"}[event], groupIndex, handlerIndex)
				change := tomlChange{table: []string{"hooks", "state", key}, kv: []tomlKV{{"trusted_hash", strconv.Quote(codexHookHash(event, command, spec[1]))}}}
				content = setTomlKeys(content, change.table, change.kv)
				tomlChanges = append(tomlChanges, change)
			}
		}
	}
	if content == string(raw) {
		return changes, nil
	}
	if err := checkedTomlEdit(configPath, string(raw), content, tomlChanges); err != nil {
		return changes, err
	}
	changes = append(changes, "config.toml tool approvals and hook trust")
	return changes, fsutil.WriteFileAtomic(configPath, []byte(content), 0o600)
}

// ensureCodexHooksFeature turns on Codex's hooks feature for hooks-only Codex
// through its CLI, unless config.toml turns it off: then it says what that
// costs instead of overriding it.
func ensureCodexHooksFeature() (string, error) {
	features := codexFeatures()
	feature, known := features["hooks"]
	if features == nil || !known || feature.enabled {
		return "", nil
	}
	if value, set := codexFeatureSetting("hooks"); set && !value {
		return "warning: hooks are turned off in ~/.codex/config.toml, so hooks-only Codex sessions cannot reach the mesh (codex features enable hooks)", nil
	}
	if out, err := codexCommand(true, "features", "enable", "hooks"); err != nil {
		return "", fmt.Errorf("codex features enable hooks: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return "hooks feature turned on (codex features enable hooks)", nil
}

func installPluginAsset(name, target string) ([]string, error) {
	source, err := pluginAsset(name)
	if err != nil {
		return nil, err
	}
	if current, err := os.ReadFile(target); err == nil && string(current) == source {
		return nil, nil
	}
	return []string{"plugin " + filepath.Base(target)}, fsutil.WriteFileAtomic(target, []byte(source), 0o600)
}

// toolManifestMarker is where the OpenCode and Pi plugins take their tool
// manifest. The plugins proxy each tool to the daemon's /mcp, so setup (and
// update, which runs it) bakes in the tools this binary's daemon serves,
// listed in-process from the hub's own registration.
const toolManifestMarker = "/*REPOWIRE_TOOL_MANIFEST*/[]"

func pluginAsset(name string) (string, error) {
	var source string
	switch name {
	case "opencode":
		source = opencodePlugin
	case "pi":
		source = piPlugin
	default:
		return "", fmt.Errorf("unknown plugin asset %q", name)
	}
	if strings.Count(source, toolManifestMarker) != 1 {
		return "", fmt.Errorf("%s plugin asset has no single tool manifest marker", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tools, err := hub.AgentToolManifest(ctx)
	if err != nil {
		return "", fmt.Errorf("list the agent tools: %w", err)
	}
	manifest, err := json.Marshal(tools)
	if err != nil {
		return "", err
	}
	source = strings.Replace(source, toolManifestMarker, string(manifest), 1)
	if strings.Count(source, binaryMarker) > 1 {
		return "", fmt.Errorf("%s plugin asset has more than one binary marker", name)
	}
	binary, _ := json.Marshal(executable())
	return strings.Replace(source, binaryMarker, string(binary), 1), nil
}

// binaryMarker is where a plugin takes the repowire binary setup records,
// so it runs the same build as the hooks (Pi claims its spawn hint with
// `repowire hook spawn-hint`, #1542).
const binaryMarker = `/*REPOWIRE_BINARY*/"repowire"`

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func antigravityManifestPath() string {
	return home(".gemini", "antigravity-cli", "import_manifest.json")
}
func removeLegacyAntigravityManifestEntry() error {
	path := antigravityManifestPath()
	data, err := readJSON(path, false)
	if err != nil {
		return err
	}
	items, _ := data["imports"].([]any)
	kept := []any{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if fmt.Sprint(item["name"]) != "repowire" {
			kept = append(kept, raw)
		}
	}
	if len(kept) == len(items) {
		return nil
	}
	if len(kept) == 0 {
		return removeIfExists(path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if raw, err = setJSONValue(raw, "imports", kept, true); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, raw, 0o600)
}
func uninstallAntigravity() error {
	if err := os.RemoveAll(home(".gemini", "antigravity-cli", "plugins", "repowire")); err != nil {
		return err
	}
	return removeLegacyAntigravityManifestEntry()
}

// cleanupRetiredRuntimeIntegrations removes only Repowire-owned entries left
// by releases that supported Gemini CLI and Antigravity. Other user settings
// and plugins are preserved.
func cleanupRetiredRuntimeIntegrations() error {
	if _, err := editJSONHooks(home(".gemini", "settings.json"), removeRepowireHooks("SessionStart", "SessionEnd", "BeforeAgent", "AfterAgent")); err != nil {
		return err
	}
	if _, err := deleteJSONKey(home(".gemini", "settings.json"), "mcpServers.repowire"); err != nil {
		return err
	}
	return uninstallAntigravity()
}

func hookEntry(command, matcher string, timeout int) map[string]any {
	handler := map[string]any{"type": "command", "command": command}
	if timeout > 0 {
		handler["timeout"] = timeout
	}
	entry := map[string]any{"hooks": []any{handler}}
	if matcher != "" {
		entry["matcher"] = matcher
	}
	return entry
}

// replaceHook puts entry where Repowire's hook for event already is (at the
// end if it has none) and drops any other Repowire entry, so a current
// install is left exactly as it was.
func replaceHook(hooks map[string]any, event string, entry map[string]any) {
	items, _ := hooks[event].([]any)
	out := make([]any, 0, len(items)+1)
	placed := false
	for _, raw := range items {
		existing, _ := raw.(map[string]any)
		if !isRepowireHook(existing) {
			out = append(out, raw)
		} else if !placed {
			out = append(out, entry)
			placed = true
		}
	}
	if !placed {
		out = append(out, entry)
	}
	hooks[event] = out
}
func removeRepowireEntries(hooks map[string]any, event string) {
	items, _ := hooks[event].([]any)
	kept := items[:0]
	for _, raw := range items {
		entry, _ := raw.(map[string]any)
		if !isRepowireHook(entry) {
			kept = append(kept, raw)
		}
	}
	if len(kept) == 0 {
		delete(hooks, event)
	} else {
		hooks[event] = kept
	}
}
func isRepowireHook(entry map[string]any) bool {
	items, _ := entry["hooks"].([]any)
	for _, raw := range items {
		handler, _ := raw.(map[string]any)
		if strings.Contains(fmt.Sprint(handler["command"]), "repowire") {
			return true
		}
		if strings.Contains(fmt.Sprint(handler["command"]), executable()) {
			return true
		}
	}
	return false
}

func codexHookHash(event, command, matcher string) string {
	label := map[string]string{"SessionStart": "session_start", "Stop": "stop", "UserPromptSubmit": "user_prompt_submit"}[event]
	identity := map[string]any{"event_name": label, "hooks": []any{map[string]any{"async": false, "command": command, "timeout": 600, "type": "command"}}}
	if matcher != "" {
		identity["matcher"] = matcher
	}
	raw, _ := json.Marshal(identity)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// removeRepowireHooks is an editJSONHooks edit taking Repowire's entries out
// of events.
func removeRepowireHooks(events ...string) func(map[string]any) {
	return func(hooks map[string]any) {
		for _, event := range events {
			removeRepowireEntries(hooks, event)
		}
	}
}
func uninstallCodex() error {
	if _, err := editJSONHooks(home(".codex", "hooks.json"), removeRepowireHooks("SessionStart", "Stop", "UserPromptSubmit", "SessionEnd")); err != nil {
		return err
	}
	if _, err := execLookPath("codex"); err == nil {
		if out, err := codexCommand(true, "mcp", "remove", "repowire"); err != nil {
			return fmt.Errorf("codex mcp remove repowire: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	// What `codex mcp remove` leaves (tool approvals), or everything when
	// Codex itself is gone.
	path := home(".codex", "config.toml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	content := removeTomlTables(string(raw), []string{"mcp_servers", "repowire"})
	if content == string(raw) {
		return nil
	}
	if err := checkedTomlEdit(path, string(raw), content, []tomlChange{{table: []string{"mcp_servers", "repowire"}, remove: true}}); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, []byte(content), 0o600)
}
func runRuntimeInstall(name string, argv []string) int {
	action := "status"
	if len(argv) > 0 {
		action = argv[0]
	}
	switch action {
	case "install":
		changes, err := installRuntime(name)
		if err != nil {
			return fatal(err)
		}
		printChanges(name, changes)
		if name == "codex" {
			fmt.Println(codexTransportNote(codexAutoStartsAppServer()))
		}
		return 0
	case "uninstall":
		if err := uninstallRuntime(name); err != nil {
			return fatal(err)
		}
		fmt.Println(name, "transport removed")
		return 0
	case "status":
		fmt.Printf("%s runtime: %s; integration: %s\n", name,
			map[bool]string{true: "detected", false: "not detected"}[runtimeAvailable(name)],
			map[bool]string{true: "installed", false: "not installed"}[runtimeIntegrated(name)])
		if name == "claude-code" {
			settings, _ := readJSON(home(".claude", "settings.json"), false)
			if bin := hookBinary(settings); bin != "" && bin != executable() {
				fmt.Printf("hooks run %s, not this binary (%s); run `repowire setup claude`\n", bin, executable())
			}
		}
		return 0
	default:
		return usage(name + " <install|uninstall|status>")
	}
}

// codexTransportNote says which Codex transport install chose and, for the
// App Server, which launches it cannot reach.
func codexTransportNote(appServer bool) string {
	if !appServer {
		return "codex: hooks transport (this Codex has no shared App Server); every Codex session registers through its hooks"
	}
	return "codex: App Server transport; the repowire-codex bridge delivers to sessions on Codex's shared App Server. " +
		"Sessions launched with --no-daemon, --profile/-p, --search, --oss, --strict-config, --approve-for-me, or a -c override other than a boolean features.* toggle " +
		"run a private server and cannot receive messages; put those settings in ~/.codex/config.toml instead"
}

func runtimeIntegrated(name string) bool {
	switch name {
	case "claude-code":
		settings, _ := readJSON(home(".claude", "settings.json"), false)
		hooks, _ := settings["hooks"].(map[string]any)
		root, _ := readJSON(home(".claude.json"), false)
		servers, _ := root["mcpServers"].(map[string]any)
		return hasRepowireHook(hooks, "Stop") && servers["repowire"] != nil
	case "codex":
		raw, _ := os.ReadFile(home(".codex", "config.toml"))
		return strings.Contains(string(raw), "[mcp_servers.repowire]")
	case "opencode":
		_, err := os.Stat(home(".config", "opencode", "plugins", "repowire.ts"))
		return err == nil
	case "pi":
		_, err := os.Stat(home(".pi", "agent", "extensions", "repowire.ts"))
		return err == nil
	default:
		return false
	}
}

func hasRepowireHook(hooks map[string]any, event string) bool {
	entries, _ := hooks[event].([]any)
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		if isRepowireHook(entry) {
			return true
		}
	}
	return false
}

func installTmuxLifecycle() error {
	if _, err := exec.LookPath("tmux"); err != nil {
		return nil
	}
	exe := strconv.Quote(executable())
	defs := [][]string{{"pane-exited", "-gw", exe + " lifecycle pane-died '#{hook_pane}'"}, {"session-closed", "-g", exe + " lifecycle session-closed '#{session_name}'"}, {"after-rename-session", "-g", exe + " lifecycle session-renamed '#{session_name}'"}, {"after-rename-window", "-gw", exe + " lifecycle window-renamed '#{window_name}' '#{session_name}'"}, {"client-detached", "-g", exe + " lifecycle client-detached '#{session_name}'"}}
	for _, def := range defs {
		command := "run-shell -b -- " + strconv.Quote(def[2])
		if out, err := tmuxcmd.Command("set-hook", def[1], def[0]+"[42]", command).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %s", def[0], strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func runService(argv []string) int {
	if len(argv) == 0 {
		return usage(daemonUsage)
	}
	switch argv[0] {
	case "install":
		if err := installService(); err != nil {
			return fatal(err)
		}
		fmt.Println("service installed")
		return 0
	case "start":
		if err := startService(); err != nil {
			return fatal(err)
		}
		fmt.Println("service started")
		return 0
	case "restart":
		component := "daemon"
		if len(argv) > 1 {
			component = argv[1]
		}
		var err error
		switch component {
		case "daemon":
			err = restartService()
		case "bridge":
			err = restartCodexBridgeService()
		case "all":
			if err = restartService(); err == nil {
				err = restartCodexBridgeService()
			}
		default:
			return usage("daemon restart [daemon|bridge|all]")
		}
		if err != nil {
			return fatal(err)
		}
		fmt.Println(component + " service restarted")
		return 0
	case "status":
		return serviceStatus()
	case "uninstall":
		if err := uninstallService(); err != nil {
			return fatal(err)
		}
		fmt.Println("service removed")
		return 0
	default:
		return usage(daemonUsage)
	}
}

func serviceLabel() string                  { return "io.repowire.daemon" }
func codexAppServerLabel() string           { return "io.repowire.codex-app-server" }
func codexBridgeLabel() string              { return "io.repowire.codex-bridge" }
func mobileServiceLabel(name string) string { return "io.repowire." + name }

func mobileServiceInstalled(name string) bool {
	if runtime.GOOS == "darwin" {
		_, err := os.Stat(home("Library", "LaunchAgents", mobileServiceLabel(name)+".plist"))
		return err == nil
	}
	_, err := os.Stat(home(".config", "systemd", "user", "repowire-"+name+".service"))
	return err == nil
}

func mobileServiceRunning(name string) bool {
	if runtime.GOOS == "darwin" {
		return launchAgentLoaded(mobileServiceLabel(name))
	}
	return systemdServiceActive("repowire-" + name + ".service")
}

const obsoleteServiceLabel = "com.repowire.daemon"

// daemonStopTimeout is how long the service manager waits after SIGTERM
// before it kills the daemon: longer than the daemon's own shutdown (a 10s
// connection drain, then the hub, inbox, routing history and ask flush), so a
// stop never cuts the final state write short. launchd's default is 20s.
const daemonStopTimeout = 30 * time.Second

// daemonSystemdUnit is the daemon's systemd user unit.
func daemonSystemdUnit() string {
	return fmt.Sprintf("[Unit]\nDescription=Repowire daemon\n[Service]\nExecStart=%s serve\nRestart=always\nTimeoutStopSec=%d\n[Install]\nWantedBy=default.target\n", executable(), int(daemonStopTimeout.Seconds()))
}

func installService() error {
	pathValue := serviceEnvironmentPath(os.Getenv("PATH"))
	if runtime.GOOS == "darwin" {
		dir := home("Library", "LaunchAgents")
		_ = os.MkdirAll(dir, 0o755)
		obsoletePath := filepath.Join(dir, obsoleteServiceLabel+".plist")
		_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+obsoleteServiceLabel).Run()
		_ = os.Remove(obsoletePath)
		path := filepath.Join(dir, serviceLabel()+".plist")
		logPath := logfile.Path("daemon.log")
		locale := os.Getenv("LC_ALL")
		if locale == "" {
			locale = os.Getenv("LANG")
		}
		if locale == "" {
			locale = "en_US.UTF-8"
		}
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>serve</string></array><key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string><key>LC_ALL</key><string>%s</string></dict><key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>ExitTimeOut</key><integer>%d</integer><key>Umask</key><integer>63</integer><key>StandardOutPath</key><string>%s</string><key>StandardErrorPath</key><string>%s</string></dict></plist>`, serviceLabel(), executable(), html.EscapeString(pathValue), html.EscapeString(locale), int(daemonStopTimeout.Seconds()), logPath, logPath)
		if err := os.WriteFile(path, []byte(plist), 0o600); err != nil {
			return err
		}
		privateLog(logPath)
		if err := reloadLaunchAgent(serviceLabel(), path); err != nil {
			return err
		}
		if err := installCodexBridgeService(pathValue, locale); err != nil {
			return err
		}
		return installConfiguredMobileServices(pathValue, locale)
	}
	dir := home(".config", "systemd", "user")
	_ = os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "repowire.service"), []byte(daemonSystemdUnit()), 0o600); err != nil {
		return err
	}
	if err := installCodexBridgeService(pathValue, ""); err != nil {
		return err
	}
	if err := installConfiguredMobileServices(pathValue, ""); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return exec.Command("systemctl", "--user", "enable", "--now", "repowire.service").Run()
}

func serviceEnvironmentPath(raw string) string {
	if raw == "" {
		return "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	}
	userHome, _ := os.UserHomeDir()
	protected := make([]string, 0, 7)
	for _, name := range []string{"Desktop", "Documents", "Downloads", "Movies", "Music", "Pictures"} {
		protected = append(protected, filepath.Join(userHome, name))
	}
	protected = append(protected, filepath.Join(userHome, ".codex", "tmp"))
	seen := map[string]bool{}
	cleaned := make([]string, 0, len(filepath.SplitList(raw)))
	for _, entry := range filepath.SplitList(raw) {
		entry = filepath.Clean(entry)
		if entry == "." || seen[entry] {
			continue
		}
		skip := false
		for _, root := range protected {
			if entry == root || strings.HasPrefix(entry, root+string(filepath.Separator)) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		seen[entry] = true
		cleaned = append(cleaned, entry)
	}
	return strings.Join(cleaned, string(os.PathListSeparator))
}

func installConfiguredMobileServices(pathValue, locale string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	configured := map[string]bool{
		"telegram": cfg.Telegram.BotToken != "" && cfg.Telegram.ChatID != "",
		"slack":    cfg.Slack.BotToken != "" && cfg.Slack.AppToken != "" && cfg.Slack.ChannelID != "",
	}
	for _, name := range []string{"telegram", "slack"} {
		if !configured[name] {
			if err := removeMobileService(name); err != nil {
				return err
			}
			continue
		}
		if err := installMobileService(name, pathValue, locale); err != nil {
			return err
		}
	}
	return nil
}

func installMobileService(name, pathValue, locale string) error {
	if runtime.GOOS == "darwin" {
		dir := home("Library", "LaunchAgents")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		path := filepath.Join(dir, mobileServiceLabel(name)+".plist")
		logPath := logfile.Path(name + ".log")
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>daemon</string><string>run</string><string>%s</string></array><key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string><key>LC_ALL</key><string>%s</string></dict><key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>Umask</key><integer>63</integer><key>StandardOutPath</key><string>%s</string><key>StandardErrorPath</key><string>%s</string></dict></plist>`, mobileServiceLabel(name), executable(), name, html.EscapeString(pathValue), html.EscapeString(locale), logPath, logPath)
		if err := os.WriteFile(path, []byte(plist), 0o600); err != nil {
			return err
		}
		privateLog(logPath)
		return reloadLaunchAgent(mobileServiceLabel(name), path)
	}
	unitName := "repowire-" + name + ".service"
	unit := fmt.Sprintf("[Unit]\nDescription=Repowire %s peer\nAfter=repowire.service\nWants=repowire.service\n[Service]\nEnvironment=\"PATH=%s\"\nExecStart=%s daemon run %s\nRestart=always\n[Install]\nWantedBy=default.target\n", name, pathValue, executable(), name)
	path := home(".config", "systemd", "user", unitName)
	if err := os.WriteFile(path, []byte(unit), 0o600); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return exec.Command("systemctl", "--user", "enable", "--now", unitName).Run()
}

func removeMobileService(name string) error {
	if runtime.GOOS == "darwin" {
		label := mobileServiceLabel(name)
		path := home("Library", "LaunchAgents", label+".plist")
		_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+label).Run()
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	unitName := "repowire-" + name + ".service"
	_ = exec.Command("systemctl", "--user", "disable", "--now", unitName).Run()
	err := os.Remove(home(".config", "systemd", "user", unitName))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func installCodexBridgeService(pathValue, locale string) error {
	// Codex owns the shared App Server it auto-starts, so retire the
	// LaunchAgent that earlier releases ran in its place.
	retired, err := removeLegacyCodexAppServerService()
	if err != nil {
		return err
	}
	if !codexAutoStartsAppServer() {
		return removeCodexBridgeService()
	}
	if retired {
		// Open Codex TUIs wait to reconnect once the legacy server stops but do
		// not start a server themselves; start Codex's own so they resume now.
		if out, err := exec.Command("codex", "app-server", "daemon", "start").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "repowire: start Codex's shared App Server (open Codex sessions resume on the next `codex` launch): %v: %s\n", err, strings.TrimSpace(string(out)))
		}
	}
	if runtime.GOOS == "darwin" {
		dir := home("Library", "LaunchAgents")
		path := filepath.Join(dir, codexBridgeLabel()+".plist")
		loaded := launchAgentLoaded(codexBridgeLabel())
		logPath := logfile.Path("codex-bridge.log")
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>codex-bridge</string></array><key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string><key>LC_ALL</key><string>%s</string></dict><key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>Umask</key><integer>63</integer><key>StandardOutPath</key><string>%s</string><key>StandardErrorPath</key><string>%s</string></dict></plist>`, codexBridgeLabel(), executable(), html.EscapeString(pathValue), html.EscapeString(locale), logPath, logPath)
		// A loaded bridge carries live Codex peers, so it is only bounced when
		// its definition actually changed (for example a new binary path after
		// an update); an unchanged or absent plist leaves it running.
		previous, readErr := os.ReadFile(path)
		unchanged := readErr != nil || string(previous) == plist
		if err := os.WriteFile(path, []byte(plist), 0o600); err != nil {
			return err
		}
		privateLog(logPath)
		if loaded && unchanged {
			return nil
		}
		return reloadLaunchAgent(codexBridgeLabel(), path)
	}
	unit := codexBridgeSystemdUnit(pathValue)
	path := home(".config", "systemd", "user", "repowire-codex.service")
	active := systemdServiceActive("repowire-codex.service")
	if err := os.WriteFile(path, []byte(unit), 0o600); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	if active {
		return nil
	}
	return exec.Command("systemctl", "--user", "enable", "--now", "repowire-codex.service").Run()
}

func launchAgentLoaded(label string) bool {
	return exec.Command("launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+label).Run() == nil
}

// reloadLaunchAgent (re)loads a LaunchAgent from a plist that may have just
// been rewritten. Bootstrapping over an already-loaded label keeps launchd's
// cached definition (a new program path never takes effect), and bootout is
// asynchronous: a bootstrap issued right behind it fails with "5: Input/output
// error". So: bootout, wait for the label to leave the domain, then bootstrap
// with a few retries, surfacing launchctl's own message on final failure.
func reloadLaunchAgent(label, path string) error {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+label).Run()
	// The old process may take up to its ExitTimeOut to leave the domain.
	for deadline := time.Now().Add(daemonStopTimeout + 5*time.Second); launchAgentLoaded(label) && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
	}
	var err error
	for attempt := 0; attempt < 10; attempt++ {
		out, runErr := exec.Command("launchctl", "bootstrap", domain, path).CombinedOutput()
		if runErr == nil {
			return nil
		}
		err = fmt.Errorf("launchctl bootstrap %s: %w: %s", label, runErr, strings.TrimSpace(string(out)))
		time.Sleep(500 * time.Millisecond)
	}
	return err
}

func systemdServiceActive(unit string) bool {
	return exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run() == nil
}

func codexBridgeSystemdUnit(pathValue string) string {
	return fmt.Sprintf("[Unit]\nDescription=Repowire Codex thread bridge\nAfter=repowire.service\nWants=repowire.service\n[Service]\nEnvironment=\"PATH=%s\"\nExecStart=%s codex-bridge\nRestart=always\n[Install]\nWantedBy=default.target\n", pathValue, executable())
}

// codexFeature is one row of `codex features list`.
type codexFeature struct {
	stage   string
	enabled bool
}

func codexFeatures() map[string]codexFeature {
	out, err := codexCommand(false, "features", "list")
	if err != nil {
		return nil
	}
	features := map[string]codexFeature{}
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) >= 3 {
			features[fields[0]] = codexFeature{stage: strings.Join(fields[1:len(fields)-1], " "), enabled: fields[len(fields)-1] == "true"}
		}
	}
	return features
}

// codexAppServerFeature is the Codex feature that starts its shared App
// Server on its own (on by default since 0.158). The bridge only attaches to
// that server, so without it Codex stays on hooks.
const codexAppServerFeature = "daemon_auto_start"

// codexAutoStartsAppServer reports whether Codex starts its shared App Server.
func codexAutoStartsAppServer() bool {
	return codexFeatures()[codexAppServerFeature].enabled
}

// ensureCodexAppServer turns on Codex's shared App Server, so Codex sessions
// get a native inbox, where this Codex has the feature and the user has not
// turned it off in config.toml. It reports whether the App Server is on and
// whether this call turned it on.
func ensureCodexAppServer() (on, turnedOn bool, err error) {
	feature, known := codexFeatures()[codexAppServerFeature]
	if feature.enabled || !known || !codexFeatureUsable(feature.stage) || codexFeatureTurnedOff(codexAppServerFeature) {
		return feature.enabled, false, nil
	}
	if out, err := codexCommand(true, "features", "enable", codexAppServerFeature); err != nil {
		return false, false, fmt.Errorf("codex features enable %s: %w: %s", codexAppServerFeature, err, strings.TrimSpace(string(out)))
	}
	return true, true, nil
}

func codexFeatureUsable(stage string) bool {
	return stage == "stable" || stage == "beta" || stage == "experimental"
}

// codexFeatureTurnedOff reports whether ~/.codex/config.toml sets the feature
// to false, in any TOML form: the user's choice, which setup keeps. `codex
// features list` shows only the effective state, not whether it was chosen.
func codexFeatureTurnedOff(name string) bool {
	value, set := codexFeatureSetting(name)
	return set && !value
}

// codexHooksOnlyHint says how to give hooks-only Codex its App Server, or ""
// when Codex already runs it.
func codexHooksOnlyHint() string {
	feature, known := codexFeatures()[codexAppServerFeature]
	switch {
	case feature.enabled:
		return ""
	case !known || !codexFeatureUsable(feature.stage):
		return "this Codex has no shared App Server; upgrade Codex, then run repowire setup"
	case codexFeatureTurnedOff(codexAppServerFeature):
		return codexAppServerFeature + " is off in ~/.codex/config.toml; run codex features enable " + codexAppServerFeature + ", then repowire setup"
	default:
		return "run repowire setup to turn on the Codex App Server"
	}
}

func removeCodexBridgeService() error {
	if runtime.GOOS == "darwin" {
		path := home("Library", "LaunchAgents", codexBridgeLabel()+".plist")
		_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid()), path).Run()
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	_ = exec.Command("systemctl", "--user", "disable", "--now", "repowire-codex.service").Run()
	err := os.Remove(home(".config", "systemd", "user", "repowire-codex.service"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// removeLegacyCodexAppServerService unloads the Codex App Server LaunchAgent
// that releases before Codex auto-started its own shared server installed.
func removeLegacyCodexAppServerService() (bool, error) {
	if runtime.GOOS != "darwin" {
		return false, nil
	}
	path := home("Library", "LaunchAgents", codexAppServerLabel()+".plist")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return false, nil
	}
	_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+codexAppServerLabel()).Run()
	return true, os.Remove(path)
}

func startService() error {
	if runtime.GOOS == "darwin" {
		if err := startLaunchAgent(serviceLabel()); err != nil {
			return err
		}
		if _, err := os.Stat(home("Library", "LaunchAgents", codexBridgeLabel()+".plist")); err == nil {
			if err := startLaunchAgent(codexBridgeLabel()); err != nil {
				return err
			}
		}
		for _, name := range []string{"telegram", "slack"} {
			label := mobileServiceLabel(name)
			if _, err := os.Stat(home("Library", "LaunchAgents", label+".plist")); err == nil {
				if err := startLaunchAgent(label); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := exec.Command("systemctl", "--user", "start", "repowire.service").Run(); err != nil {
		return err
	}
	if _, err := os.Stat(home(".config", "systemd", "user", "repowire-codex.service")); err == nil {
		if err := exec.Command("systemctl", "--user", "start", "repowire-codex.service").Run(); err != nil {
			return err
		}
	}
	for _, name := range []string{"telegram", "slack"} {
		unit := "repowire-" + name + ".service"
		if _, err := os.Stat(home(".config", "systemd", "user", unit)); err == nil {
			if err := exec.Command("systemctl", "--user", "start", unit).Run(); err != nil {
				return err
			}
		}
	}
	return nil
}

func startLaunchAgent(label string) error {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	if err := exec.Command("launchctl", "kickstart", domain+"/"+label).Run(); err == nil {
		return nil
	}
	return exec.Command("launchctl", "bootstrap", domain, home("Library", "LaunchAgents", label+".plist")).Run()
}

func restartService() error {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+obsoleteServiceLabel).Run()
		_ = os.Remove(home("Library", "LaunchAgents", obsoleteServiceLabel+".plist"))
		if err := exec.Command("launchctl", "kickstart", "-k", "gui/"+strconv.Itoa(os.Getuid())+"/"+serviceLabel()).Run(); err != nil {
			return err
		}
		return nil
	}
	if err := exec.Command("systemctl", "--user", "restart", "repowire.service").Run(); err != nil {
		return err
	}
	return nil
}

func restartCodexBridgeService() error {
	if runtime.GOOS == "darwin" {
		path := home("Library", "LaunchAgents", codexBridgeLabel()+".plist")
		if _, err := os.Stat(path); err != nil {
			return err
		}
		return exec.Command("launchctl", "kickstart", "-k", "gui/"+strconv.Itoa(os.Getuid())+"/"+codexBridgeLabel()).Run()
	}
	return exec.Command("systemctl", "--user", "restart", "repowire-codex.service").Run()
}
func stopService() error {
	if runtime.GOOS == "darwin" {
		for _, name := range []string{"telegram", "slack"} {
			_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+mobileServiceLabel(name)).Run()
		}
		_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+codexBridgeLabel()).Run()
		return exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+serviceLabel()).Run()
	}
	for _, name := range []string{"telegram", "slack"} {
		_ = exec.Command("systemctl", "--user", "stop", "repowire-"+name+".service").Run()
	}
	_ = exec.Command("systemctl", "--user", "stop", "repowire-codex.service").Run()
	return exec.Command("systemctl", "--user", "stop", "repowire.service").Run()
}
func serviceStatus() int {
	var commands []*exec.Cmd
	if runtime.GOOS == "darwin" {
		commands = append(commands, exec.Command("launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+serviceLabel()))
		if _, err := os.Stat(home("Library", "LaunchAgents", codexBridgeLabel()+".plist")); err == nil {
			commands = append(commands, exec.Command("launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+codexBridgeLabel()))
		}
		for _, name := range []string{"telegram", "slack"} {
			label := mobileServiceLabel(name)
			if _, err := os.Stat(home("Library", "LaunchAgents", label+".plist")); err == nil {
				commands = append(commands, exec.Command("launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+label))
			}
		}
	} else {
		commands = append(commands, exec.Command("systemctl", "--user", "status", "repowire.service", "--no-pager"))
		if _, err := os.Stat(home(".config", "systemd", "user", "repowire-codex.service")); err == nil {
			commands = append(commands, exec.Command("systemctl", "--user", "status", "repowire-codex.service", "--no-pager"))
		}
		for _, name := range []string{"telegram", "slack"} {
			unit := "repowire-" + name + ".service"
			if _, err := os.Stat(home(".config", "systemd", "user", unit)); err == nil {
				commands = append(commands, exec.Command("systemctl", "--user", "status", unit, "--no-pager"))
			}
		}
	}
	for _, cmd := range commands {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return 1
		}
	}
	return 0
}
func uninstallService() error {
	for _, name := range []string{"telegram", "slack"} {
		if err := removeMobileService(name); err != nil {
			return err
		}
	}
	if err := removeCodexBridgeService(); err != nil {
		return err
	}
	if _, err := removeLegacyCodexAppServerService(); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		for _, label := range []string{serviceLabel(), obsoleteServiceLabel} {
			path := home("Library", "LaunchAgents", label+".plist")
			_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+label).Run()
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	}
	_ = exec.Command("systemctl", "--user", "disable", "--now", "repowire.service").Run()
	return os.Remove(home(".config", "systemd", "user", "repowire.service"))
}

func readJSON(path string, strict bool) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		if strict {
			return nil, fmt.Errorf("corrupted JSON at %s: %w", path, err)
		}
		return map[string]any{}, nil
	}
	return data, nil
}
func mapChild(parent map[string]any, key string) map[string]any {
	if child, ok := parent[key].(map[string]any); ok {
		return child
	}
	child := map[string]any{}
	parent[key] = child
	return child
}
func home(parts ...string) string {
	base, _ := os.UserHomeDir()
	return filepath.Join(append([]string{base}, parts...)...)
}

func runBuildUI() int {
	cmd := exec.Command("npm", "run", "build")
	cmd.Dir = "web"
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fatal(err)
	}
	return 0
}
func runUpdate() int {
	code := installUpdate()
	if code == 0 {
		hintStaleHooks()
	}
	return code
}

// hintStaleHooks names rehook --stale after an update when agents' hooks
// still run the old binary (#703): a running hook keeps its code until it
// is replaced. The restarted daemon may take a few seconds to see the hooks
// reconnect, so it asks a few times; a daemon it cannot reach says nothing.
func hintStaleHooks() {
	c, err := newClient()
	if err != nil {
		return
	}
	for i := 0; i < 3; i++ {
		result, err := c.request(http.MethodPost, "/peers/rehook", map[string]any{"apply": false})
		if peers, _ := result["peers"].([]any); err == nil && len(peers) > 0 {
			fmt.Printf("\n%d running agent(s) still use hooks from the previous binary. Replace them with: repowire peers rehook --stale --apply\n", len(peers))
			return
		}
		time.Sleep(time.Second)
	}
}

func installUpdate() int {
	args := "--non-interactive"
	if channelConfigured() {
		args += " --experimental-channels"
	}
	if path, err := os.Executable(); err == nil {
		stable := stableExecutable(path)
		if resolved, err := filepath.EvalSymlinks(path); err == nil && homebrewCellarPath(resolved) {
			if code := runExternal("brew", "upgrade", "repowire"); code != 0 {
				return code
			}
			return runExternal(stable, append([]string{"setup"}, strings.Fields(args)...)...)
		}
	}
	command := "curl -fsSL https://raw.githubusercontent.com/prassanna-ravishankar/repowire/main/install.sh | sh -s -- " + args
	return runExternal("sh", "-c", command)
}

func channelConfigured() bool {
	root, _ := readJSON(home(".claude.json"), false)
	servers, _ := root["mcpServers"].(map[string]any)
	return servers["repowire-channel"] != nil
}
func runUninstall(argv []string) int {
	a := parse(argv, "yes")
	if len(a.pos) > 1 {
		return usage("uninstall [RUNTIME] [--yes]")
	}
	if len(a.pos) == 1 {
		for _, rt := range runtimeBackends {
			if rt.name == a.pos[0] || rt.backend == a.pos[0] {
				return runRuntimeInstall(rt.backend, []string{"uninstall"})
			}
		}
		return usage("uninstall [claude|codex|opencode|pi] [--yes]")
	}
	for _, name := range []string{"claude-code", "codex", "opencode", "pi"} {
		_ = uninstallRuntime(name)
	}
	_ = cleanupRetiredRuntimeIntegrations()
	_ = uninstallService()
	if a.bool("yes") {
		_ = os.RemoveAll(home(".repowire"))
	}
	fmt.Println("Repowire integrations removed")
	return 0
}

func runRelay(argv []string) int {
	if len(argv) == 0 {
		return usage("advanced relay <start|generate-key|rotate-key|pair|devices>")
	}
	switch argv[0] {
	case "rotate-key":
		return runRotateKey(argv[1:])
	case "pair":
		return runPair(argv[1:])
	case "devices":
		return runDevices(argv[1:])
	}
	a := parse(argv[1:])
	switch argv[0] {
	case "generate-key":
		fmt.Printf("Generated API key for %s:\n  rw_%s\n", a.string("user-id", "default"), randomToken())
		return 0
	case "start":
		host := a.string("host", "0.0.0.0")
		port := a.integer("port", 8000)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		addr := host + ":" + strconv.Itoa(port)
		fmt.Println("Repowire relay listening on", addr)
		if err := relayserver.ListenAndServe(ctx, addr, relayserver.FindWebOutputDir()); err != nil {
			return fatal(err)
		}
		return 0
	default:
		return usage("advanced relay <start|generate-key|rotate-key|pair|devices>")
	}
}

func runBot(name string, argv []string) int {
	if len(argv) != 1 || argv[0] != "start" {
		return usage(name + " start")
	}
	logfile.Service(name + ".log")
	cfg, err := config.Load()
	if err != nil {
		return fatal(err)
	}
	host := cfg.Daemon.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	daemonURL := os.Getenv("REPOWIRE_DAEMON_URL")
	if daemonURL == "" {
		daemonURL = "http://" + host + ":" + strconv.Itoa(cfg.Daemon.Port)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	peer := mobile.NewDaemonPeer(daemonURL, cfg.Daemon.AuthToken, name, "/"+name, "default")
	switch name {
	case "telegram":
		if err := mobile.NewTelegram(cfg.Telegram.BotToken, cfg.Telegram.ChatID, peer).Run(ctx); err != nil {
			return fatal(err)
		}
	case "slack":
		if err := mobile.NewSlack(cfg.Slack.BotToken, cfg.Slack.AppToken, cfg.Slack.ChannelID, peer).Run(ctx); err != nil {
			return fatal(err)
		}
	}
	return 0
}

// execServe replaces this process with `repowire serve args...`, so the pid
// that `daemon run` was started as is the daemon itself. As a child, serve
// outlived a SIGTERM sent to its parent alone (a supervisor, a container stop,
// kill <pid>) and kept the port, and the next start failed (#1044).
func execServe(args ...string) int {
	exe := executable()
	path, err := exec.LookPath(exe)
	if err != nil {
		return fatal(err)
	}
	return fatal(syscall.Exec(path, append([]string{exe, "serve"}, args...), os.Environ()))
}

var runExternal = func(name string, args ...string) int {
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fatal(err)
	}
	return 0
}

// privateLog makes a service's existing log readable by its owner only. The
// plists set Umask 077 (63), so launchd creates new logs 0600; a log from
// before keeps its old mode until this. A log can hold what a request carried
// (a bot token in a URL, from an old daemon).
func privateLog(path string) {
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(path, 0o600)
	}
}
