package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/hooks"

	"gopkg.in/yaml.v3"
)

func TestParseFlagsAfterPositionals(t *testing.T) {
	a := parse([]string{"peer", "hello", "--circle", "two", "--dry-run", "-m", "again"}, "dry-run")
	if strings.Join(a.pos, "|") != "peer|hello" || a.string("circle", "") != "two" || !a.bool("dry-run") || a.string("message", "") != "again" {
		t.Fatalf("unexpected parse: %+v", a)
	}
}

func TestCLIPeerIdentityUsesRegisteredPaneWithoutLazyRegistration(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/peers/by-pane/%25" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-3-current", "display_name": "repowire-codex"})
	}))
	defer server.Close()
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("TMUX_PANE", "%25")

	identity, err := cliPeerIdentity(&client{base: server.URL, http: server.Client()})
	if err != nil || identity != "repow-3-current" || requests != 1 {
		t.Fatalf("identity = %q, requests = %d, err = %v", identity, requests, err)
	}
}

// A pane id is unique only within its tmux server, so the lookup names the
// server from $TMUX (#1033). The socket path does not exist: nothing here may
// reach a live tmux server.
func TestCLIPeerIdentityNamesTheTmuxServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/peers/by-pane/%25" || r.URL.Query().Get("tmux_socket") != "/no/such/rwsock" {
			t.Errorf("request = %s %s", r.Method, r.URL.String())
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-3-current"})
	}))
	defer server.Close()
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("TMUX_PANE", "%25")
	t.Setenv("TMUX", "/no/such/rwsock,1,0")

	if identity, err := cliPeerIdentity(&client{base: server.URL, http: server.Client()}); err != nil || identity != "repow-3-current" {
		t.Fatalf("identity = %q, err = %v", identity, err)
	}
}

func TestCLIPeerIdentityOutsideTmuxIsAdminIdentity(t *testing.T) {
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("TMUX_PANE", "")
	identity, err := cliPeerIdentity(&client{})
	if err != nil || identity != "repowire-cli" {
		t.Fatalf("identity = %q, err = %v", identity, err)
	}
}

// inRexBlock places this test in a rex block on a server that does not
// exist, outside tmux, with a fake rex that answers inspect and process from
// the rexcmd fixtures, so nothing reaches a live rex or tmux server.
func inRexBlock(t *testing.T) (block, server string) {
	t.Helper()
	block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///no/such/rex.sock"
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REX_BLOCK", block)
	t.Setenv("REX_SERVER", server)
	fixtures, err := filepath.Abs("../rexcmd/testdata")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in inspect) cat '" + fixtures + "/session.json'; exit 0;; process) cat '" + fixtures + "/process.json'; exit 0;; esac; done\necho \"Error: unexpected call: $*\" >&2; exit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
	return block, server
}

// Inside a rex block the CLI names its agent by $REX_BLOCK on $REX_SERVER,
// as the hooks do (#1491), not by $TMUX_PANE alone.
func TestCLIPeerIdentityNamesTheRexBlock(t *testing.T) {
	block, rexServer := inRexBlock(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/peers/by-pane/"+block || r.URL.Query().Get("tmux_socket") != rexServer {
			t.Errorf("request = %s %s", r.Method, r.URL.String())
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-rex"})
	}))
	defer server.Close()
	if identity, err := cliPeerIdentity(&client{base: server.URL, http: server.Client()}); err != nil || identity != "repow-rex" {
		t.Fatalf("identity = %q, err = %v", identity, err)
	}
}

// A shell in a tmux nested in a rex block that lost $TMUX_PANE is not the
// outer block's agent (#1491 review): it names no place.
func TestCallerPlaceInTmuxWithoutAPaneIsNotTheRexBlock(t *testing.T) {
	inRexBlock(t)
	t.Setenv("TMUX", "/no/such/rwsock,1,0")
	if got := callerPlace(); got.ID != "" {
		t.Fatalf("callerPlace() = %+v, want none", got)
	}
}

// A spawn's opening message is sent from its spawner: a person's pane no
// agent holds (404) sends it unattributed, and any other identity failure
// stops the spawn rather than send it under a default identity.
func TestSenderForMessage(t *testing.T) {
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("TMUX", "/no/such/rwsock,1,0")
	t.Setenv("TMUX_PANE", "%25")
	for status, wantErr := range map[int]bool{http.StatusNotFound: false, http.StatusInternalServerError: true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "no"})
		}))
		from, err := senderForMessage(&client{base: server.URL, http: server.Client()})
		server.Close()
		if (err != nil) != wantErr || from != "" {
			t.Errorf("status %d: from %q, err %v", status, from, err)
		}
	}
}

// The circle of a rex block is its session's, as the hooks derive it, so
// spawn and whoami --register default to it.
func TestOwnCircleInARexBlock(t *testing.T) {
	inRexBlock(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(config, []byte("daemon:\n  circle_boundary: session\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOWIRE_CONFIG", config)
	t.Setenv("REPOWIRE_DAEMON__CIRCLE_BOUNDARY", "")
	if got := ownCircle(); got != "mesh" {
		t.Fatalf("ownCircle() = %q, want the rex session's circle", got)
	}
}

func TestOrchestratorStartOnlyIncludesSourcePaneForCurrentCircle(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/peers/by-pane/%42" {
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-mesh-spawner"})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/spawn" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port := endpoint.Port()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("TMUX_PANE", "%42")
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nprintf 'mesh\\t@9\\tmain\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	configPath := filepath.Join(home, "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", configPath)
	if err := os.MkdirAll(filepath.Join(home, ".repowire", "orchestrator"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".repowire", "orchestrator", "AGENTS.md"), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("daemon:\n  host: %s\n  port: %s\n", endpoint.Hostname(), port)), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"orchestrator", "start", "--runtime", "codex", "--circle", "mesh"}); code != 0 {
		t.Fatalf("orchestrator start exited %d", code)
	}
	if got := body["source_pane"]; got != "%42" {
		t.Fatalf("source_pane = %#v, want %%42", got)
	}
	if code := Run([]string{"orchestrator", "start", "--runtime", "codex", "--circle", "other"}); code != 0 {
		t.Fatalf("cross-circle orchestrator start exited %d", code)
	}
	if _, ok := body["source_pane"]; ok {
		t.Fatalf("cross-circle spawn included source_pane: %#v", body)
	}
	if code := Run([]string{"peer", "new", home, "--circle", "mesh"}); code != 0 {
		t.Fatalf("peer new exited %d", code)
	}
	if got := body["source_pane"]; got != "%42" {
		t.Fatalf("peer new source_pane = %#v, want %%42", got)
	}
	if code := Run([]string{"peer", "new", home, "--circle", "mesh", "-m", "review this"}); code != 0 {
		t.Fatalf("peer new with message exited %d", code)
	}
	if got := body["from_peer"]; got != "repow-mesh-spawner" {
		t.Fatalf("peer new from_peer = %#v, want registered peer id", got)
	}
	if code := Run([]string{"peer", "new", home, "--circle", "other"}); code != 0 {
		t.Fatalf("cross-circle peer new exited %d", code)
	}
	if _, ok := body["source_pane"]; ok {
		t.Fatalf("cross-circle peer spawn included source_pane: %#v", body)
	}
}

// Native clients register over HTTP and WebSocket without hook_version, so
// they must carry explicit source evidence on both paths.
func TestEmbeddedRuntimesDeclareHookProvenance(t *testing.T) {
	for name, asset := range map[string]string{"pi": piPlugin, "opencode": opencodePlugin} {
		if got := strings.Count(asset, `provenance: { source: "hook", addressable: true }`); got != 2 {
			t.Fatalf("%s declares hook provenance %d times, want 2 (POST /peers body and connect frame)", name, got)
		}
	}
}

func TestEmbeddedRuntimesDoNotOfferCircleMutation(t *testing.T) {
	for name, asset := range map[string]string{"pi": piPlugin, "opencode": opencodePlugin} {
		if strings.Contains(asset, "set_circle") {
			t.Fatalf("%s still exposes removed set_circle protocol", name)
		}
		for _, want := range []string{"circle_boundary", "window_id", "tmux_window", "pane_alive: true, circle"} {
			if !strings.Contains(asset, want) {
				t.Fatalf("%s embedded runtime lacks %q boundary parity", name, want)
			}
		}
	}
}

func TestSubcommandHelpDoesNotRunCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	if code := Run([]string{"setup", "--help"}); code != 0 {
		t.Fatalf("setup --help exited %d", code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("setup --help mutated config: %v", err)
	}
}

func TestRootHelpShowsCommandTree(t *testing.T) {
	root := newRootCommand()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"peers", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"List and manage the agents on the mesh", "list", "restart", "whoami"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("peers help missing %q:\n%s", want, output.String())
		}
	}
	for _, line := range strings.Split(output.String(), "\n") {
		if len([]rune(line)) > 80 {
			t.Fatalf("help line exceeds default width: %q", line)
		}
	}
}

func TestSetupRejectsUnknownOptionBeforeMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	if code := Run([]string{"setup", "--htp-mcp"}); code == 0 {
		t.Fatal("setup accepted an unknown option")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid setup mutated config: %v", err)
	}
}

func TestEnableDaemonMCPPreservesConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	previous := execLookPath
	execLookPath = func(name string) (string, error) { return "/bin/" + name, nil } // every runtime found
	t.Cleanup(func() { execLookPath = previous })
	if err := os.WriteFile(path, []byte("slack:\n  enabled: true\ndaemon:\n  spawn:\n    commands:\n      claude-code: claude --model opus\n      gemini: custom-gemini\n      agy: custom-agy\n      antigravity: agy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := enableDaemonMCP(false); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	raw, _ := os.ReadFile(path)
	if err := yaml.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if data["slack"] == nil {
		t.Fatal("unrelated config was dropped")
	}
	daemon := data["daemon"].(map[string]any)
	mcp := daemon["mcp_http"].(map[string]any)
	if mcp["enabled"] != true || daemon["auth_token"] == "" {
		t.Fatalf("mcp/auth not configured: %v", daemon)
	}
	commands := daemon["spawn"].(map[string]any)["commands"].(map[string]any)
	if commands["claude-code"] != "claude --model opus" || commands["antigravity"] != "agy" {
		t.Fatalf("a configured command is kept as written, a plain agy included (never the bypass template): %v", commands)
	}
	if commands["gemini"] != nil || commands["agy"] != nil {
		t.Fatalf("retired runtime commands survived setup: %v", commands)
	}
}

func TestSetupConfiguresDetectedSpawnCommandAndUpdateChecks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	previous := execLookPath
	execLookPath = func(name string) (string, error) {
		if name == "codex" || name == "agy" {
			return "/bin/" + name, nil
		}
		return "", os.ErrNotExist
	}
	t.Cleanup(func() { execLookPath = previous })
	if err := enableDaemonMCP(false); err != nil {
		t.Fatal(err)
	}
	if err := setUpdateChecks(true); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	raw, _ := os.ReadFile(path)
	if err := yaml.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	daemon := data["daemon"].(map[string]any)
	commands := daemon["spawn"].(map[string]any)["commands"].(map[string]any)
	if commands["codex"] == nil || data["updates"].(map[string]any)["check_enabled"] != true {
		t.Fatalf("setup config incomplete: %#v", data)
	}
	if commands["antigravity"] != "agy --dangerously-skip-permissions" || commands["claude-code"] != nil {
		t.Fatalf("setup writes the agy template only when agy is found: %v", commands)
	}
}

func TestRemoveTomlTables(t *testing.T) {
	got := removeTomlTables("x=1\n[mcp_servers.repowire]\ncommand=\"x\"\n[ mcp_servers . \"repowire\" . env ] # mine\nREPOWIRE_BACKEND=\"codex\"\n[mcp_servers.repowire.tools.whoami]\napproval_mode=\"approve\"\n[mcp_servers.repowire2]\nz=3\n[other]\ny=2\n", []string{"mcp_servers", "repowire"})
	if strings.Contains(got, "REPOWIRE_BACKEND") || strings.Contains(got, "whoami") || !strings.Contains(got, "[mcp_servers.repowire2]\nz=3") || !strings.Contains(got, "[other]\ny=2") {
		t.Fatalf("unexpected TOML: %q", got)
	}
}

func TestPluginAssetsExtractTypeScript(t *testing.T) {
	for _, name := range []string{"opencode", "pi"} {
		asset, err := pluginAsset(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(asset, "Repowire") || !strings.Contains(asset, "WebSocket") {
			t.Fatalf("%s asset was not extracted", name)
		}
	}
	if !strings.Contains(opencodePlugin, "dispose: async () => cleanup()") || strings.Contains(opencodePlugin, `process.once("SIGINT"`) {
		t.Fatal("OpenCode plugin does not use the native dispose lifecycle")
	}
	if strings.Contains(opencodePlugin, "client.session.list()") || !strings.Contains(opencodePlugin, `if (!peerBySession.has(sid)) ensurePeer`) {
		t.Fatal("OpenCode plugin should register only active sessions, not historical session.list rows")
	}
	if !strings.Contains(piPlugin, `pi.on("session_shutdown"`) || strings.Contains(piPlugin, `process.once("SIGINT"`) {
		t.Fatal("Pi extension does not match the native Pi lifecycle")
	}
	for name, asset := range map[string]string{"opencode": opencodePlugin, "pi": piPlugin} {
		for _, want := range []string{"repowireAuthToken", "standaloneProjectCircle", "registerPeer"} {
			if !strings.Contains(asset, want) {
				t.Fatalf("%s asset lacks %s", name, want)
			}
		}
	}
}

func TestOpenCodeInstallMigratesCanonicalPluginPath(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	legacy := filepath.Join(homeDir, ".opencode", "plugin", "repowire.ts")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := installRuntime("opencode"); err != nil {
		t.Fatal(err)
	}
	canonical := filepath.Join(homeDir, ".config", "opencode", "plugins", "repowire.ts")
	if raw, err := os.ReadFile(canonical); err != nil || !strings.Contains(string(raw), "Repowire") {
		t.Fatalf("canonical plugin = %q, %v", raw, err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy plugin was not removed: %v", err)
	}
}

func TestClaudeNativeInboxVersionGate(t *testing.T) {
	if !claudeInboxVersionSupported("2.1.224 (Claude Code)") || !claudeInboxVersionSupported("2.2.0") || claudeInboxVersionSupported("2.1.223") || claudeInboxVersionSupported("") {
		t.Fatal("Claude native inbox version gate is wrong")
	}
}

func TestChannelAssetsAndVersionGate(t *testing.T) {
	if !strings.Contains(channelServer, "Repowire") || !strings.Contains(channelPackage, "@modelcontextprotocol/sdk") {
		t.Fatal("channel assets were not embedded")
	}
	for _, want := range []string{"circle_boundary", "window_id", "tmux_window", "circle_source", "pane_id: placement.pane", "circle: placement.circle"} {
		if !strings.Contains(channelDaemonSession, want) {
			t.Fatalf("channel connector lacks %q boundary parity", want)
		}
	}
	if strings.Contains(channelDaemonSession, `?? "default"`) {
		t.Fatal("channel connector still assigns an implicit default circle")
	}
	if !versionAtLeast("2.1.80", 2, 1, 80) || !versionAtLeast("2.2.0", 2, 1, 80) || versionAtLeast("2.1.79", 2, 1, 80) {
		t.Fatal("Claude Code channel version gate is wrong")
	}
}

func TestDisableChannelKeepsNormalMCP(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", t.TempDir()) // no claude: the in-place fallback
	configPath := filepath.Join(homeDir, "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", configPath)
	if err := os.WriteFile(configPath, []byte("daemon:\n  spawn:\n    commands:\n      claude-code: "+strconv.Quote(claudeDefaultSpawnCommand+" "+claudeChannelOptIn)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(homeDir, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"repowire":{},"repowire-channel":{}},"other":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := disableChannel(); err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	servers := root["mcpServers"].(map[string]any)
	if servers["repowire"] == nil || servers["repowire-channel"] != nil || root["other"] != true {
		t.Fatalf("channel cleanup changed unrelated config: %#v", root)
	}
	command, err := claudeSpawnCommand()
	if err != nil || command != claudeDefaultSpawnCommand {
		t.Fatalf("disabled channel spawn command = %q, %v", command, err)
	}
}

func TestClaudeChannelSpawnOptInLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	writeCommand := func(command string) {
		t.Helper()
		content := "daemon:\n  spawn:\n    commands:\n      claude-code: " + strconv.Quote(command) + "\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeCommand(claudeDefaultSpawnCommand)
	if err := validateClaudeChannelSpawnCommand(); err != nil {
		t.Fatal(err)
	}
	if err := setClaudeChannelSpawnOptIn(true); err != nil {
		t.Fatal(err)
	}
	command, err := claudeSpawnCommand()
	if err != nil || command != claudeDefaultSpawnCommand+" "+claudeChannelOptIn {
		t.Fatalf("enabled channel spawn command = %q, %v", command, err)
	}

	custom := "env CLAUDE_PROFILE=orch claude --model opus"
	writeCommand(custom)
	if err := validateClaudeChannelSpawnCommand(); err == nil || !strings.Contains(err.Error(), claudeChannelOptIn) {
		t.Fatalf("custom command without opt-in was accepted: %v", err)
	}
	writeCommand(custom + " " + claudeChannelOptIn)
	if err := validateClaudeChannelSpawnCommand(); err != nil {
		t.Fatal(err)
	}
	if err := setClaudeChannelSpawnOptIn(false); err != nil {
		t.Fatal(err)
	}
	command, err = claudeSpawnCommand()
	if err != nil || command != custom {
		t.Fatalf("custom command after disable = %q, %v", command, err)
	}
}

func TestVersionGreater(t *testing.T) {
	if !versionGreater("0.18.0", "0.17.9") || versionGreater("0.17.0", "0.17.0") || versionGreater("0.16.9", "0.17.0") {
		t.Fatal("semantic version comparison is wrong")
	}
	if versionGreater("", "0.17.0") || versionGreater("not-a-version", "0.17.0") {
		t.Fatal("malformed versions must not be considered upgrades")
	}
}

func TestStableExecutableKeepsHomebrewSymlink(t *testing.T) {
	root := t.TempDir()
	cellar := filepath.Join(root, "Cellar", "repowire", "0.18.0", "bin", "repowire")
	linked := filepath.Join(root, "bin", "repowire")
	if err := os.MkdirAll(filepath.Dir(cellar), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cellar, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cellar, linked); err != nil {
		t.Fatal(err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(canonicalRoot, "bin", "repowire")
	if got := stableExecutable(cellar); got != want {
		t.Fatalf("stable executable = %q, want %q", got, want)
	}
}

func TestRemoveAntigravityManifestEntry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := antigravityManifestPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"imports": [{"name": "other"}, {"name": "repowire"}], "version": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeLegacyAntigravityManifestEntry(); err != nil {
		t.Fatal(err)
	}
	data, err := readJSON(path, true)
	if err != nil {
		t.Fatal(err)
	}
	imports, _ := data["imports"].([]any)
	if len(imports) != 1 || fmt.Sprint(imports[0].(map[string]any)["name"]) != "other" {
		t.Fatalf("imports = %#v", imports)
	}
}

func TestServiceLabelKeepsExistingInstallIdentity(t *testing.T) {
	if serviceLabel() != "io.repowire.daemon" {
		t.Fatalf("service label = %q", serviceLabel())
	}
}

func TestInstallServicePreservesPath(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(sharedServerCodex), 0o700); err != nil {
		t.Fatal(err)
	}
	pathValue := binDir + ":/opt/homebrew/bin:/usr/bin:/bin"
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", pathValue)
	t.Setenv("LC_ALL", "C.UTF-8")
	if err := installService(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(homeDir, "Library", "LaunchAgents", serviceLabel()+".plist"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<key>PATH</key><string>"+pathValue+"</string>") {
		t.Fatalf("launchd plist does not preserve PATH: %s", raw)
	}
	if !strings.Contains(string(raw), "<key>LC_ALL</key><string>C.UTF-8</string>") {
		t.Fatalf("launchd plist does not preserve the locale: %s", raw)
	}
	if !strings.Contains(string(raw), "<key>ExitTimeOut</key><integer>30</integer>") {
		t.Fatalf("launchd plist does not give the daemon 30s to stop: %s", raw)
	}
	bridgeRaw, err := os.ReadFile(filepath.Join(homeDir, "Library", "LaunchAgents", codexBridgeLabel()+".plist"))
	if err != nil || !strings.Contains(string(bridgeRaw), "<string>codex-bridge</string>") {
		t.Fatalf("Codex bridge plist missing: %v %s", err, bridgeRaw)
	}
	if _, err := os.Stat(filepath.Join(homeDir, "Library", "LaunchAgents", codexAppServerLabel()+".plist")); !os.IsNotExist(err) {
		t.Fatalf("setup installed a Repowire-owned Codex App Server: %v", err)
	}
}

// The systemd unit gives the daemon as long to stop as the launchd plist.
func TestDaemonSystemdUnitGivesTheDaemon30sToStop(t *testing.T) {
	if unit := daemonSystemdUnit(); !strings.Contains(unit, "\nTimeoutStopSec=30\n") || !strings.Contains(unit, " serve\nRestart=always\n") {
		t.Fatalf("unit = %q", unit)
	}
}

func TestServiceEnvironmentPathDropsProtectedAndEphemeralDirectories(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	safe := filepath.Join(homeDir, ".local", "bin")
	raw := strings.Join([]string{
		safe,
		filepath.Join(homeDir, "Downloads", "google-cloud-sdk", "bin"),
		filepath.Join(homeDir, "Music", "tools"),
		filepath.Join(homeDir, ".codex", "tmp", "arg0", "shim"),
		safe,
		"/usr/bin",
	}, string(os.PathListSeparator))
	got := serviceEnvironmentPath(raw)
	want := strings.Join([]string{safe, "/usr/bin"}, string(os.PathListSeparator))
	if got != want {
		t.Fatalf("service PATH = %q, want %q", got, want)
	}
}

func TestCodexBridgeSystemdUnitPreservesPath(t *testing.T) {
	pathValue := "/home/user/.local/bin:/usr/bin:/bin"
	unit := codexBridgeSystemdUnit(pathValue)
	if !strings.Contains(unit, `Environment="PATH=`+pathValue+`"`) {
		t.Fatalf("systemd unit does not preserve PATH: %s", unit)
	}
}

func TestInstallCodexBridgePreservesLoadedBridge(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	if err := os.MkdirAll(filepath.Join(homeDir, "Library", "LaunchAgents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	launchctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/launchctl.calls\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(launchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(sharedServerCodex), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir)
	if err := installCodexBridgeService(binDir, "C.UTF-8"); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(homeDir, "launchctl.calls"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(calls)
	if strings.Contains(text, "bootout") || strings.Contains(text, "bootstrap") {
		t.Fatalf("loaded bridge was disrupted: %s", text)
	}
	if !strings.Contains(text, "print gui/") || !strings.Contains(text, codexBridgeLabel()) {
		t.Fatalf("loaded bridge was not probed: %s", text)
	}
}

// A loaded bridge whose plist changed (here: a different program path, as
// after an update) is reloaded: bootout, wait for the label to leave the
// domain, bootstrap. launchd caches the old definition otherwise.
func TestInstallCodexBridgeReloadsWhenDefinitionChanged(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	agents := filepath.Join(homeDir, "Library", "LaunchAgents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// print reports loaded until bootout has been seen.
	launchctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/launchctl.calls\"\n" +
		"case \"$1\" in bootout) touch \"$HOME/booted-out\";; print) [ ! -e \"$HOME/booted-out\" ] || exit 1;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(launchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(sharedServerCodex), 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(agents, codexBridgeLabel()+".plist")
	if err := os.WriteFile(stale, []byte("<plist>old program path</plist>"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir)
	if err := installCodexBridgeService(binDir, "C.UTF-8"); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(homeDir, "launchctl.calls"))
	text := string(calls)
	bootout, bootstrap := strings.Index(text, "bootout gui/"), strings.Index(text, "bootstrap gui/")
	if bootout < 0 || bootstrap < 0 || bootstrap < bootout || !strings.Contains(text, codexBridgeLabel()+".plist") {
		t.Fatalf("changed bridge definition was not reloaded in order: %s", text)
	}
	if written, _ := os.ReadFile(stale); strings.Contains(string(written), "old program path") {
		t.Fatal("plist was not rewritten")
	}
}

func TestInstallCodexBridgeBootstrapsWhenAbsent(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	if err := os.MkdirAll(filepath.Join(homeDir, "Library", "LaunchAgents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	launchctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/launchctl.calls\"\n[ \"$1\" != print ]\n"
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(launchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(sharedServerCodex), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir)
	if err := installCodexBridgeService(binDir, "C.UTF-8"); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(homeDir, "launchctl.calls"))
	if !strings.Contains(string(calls), "bootstrap gui/") || !strings.Contains(string(calls), codexBridgeLabel()+".plist") {
		t.Fatalf("absent bridge was not bootstrapped: %s", calls)
	}
}

func TestInstallCodexBridgeRetiresLegacyAppServer(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	agents := filepath.Join(homeDir, "Library", "LaunchAgents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	codex := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/codex.calls\"\n" + strings.TrimPrefix(sharedServerCodex, "#!/bin/sh\n")
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(codex), 0o700); err != nil {
		t.Fatal(err)
	}
	launchctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/launchctl.calls\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(launchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(agents, codexAppServerLabel()+".plist")
	if err := os.WriteFile(legacy, []byte("plist"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir)
	if err := installCodexBridgeService(binDir, "C.UTF-8"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy Codex App Server plist was not removed: %v", err)
	}
	calls, _ := os.ReadFile(filepath.Join(homeDir, "launchctl.calls"))
	if !strings.Contains(string(calls), "bootout gui/"+strconv.Itoa(os.Getuid())+"/"+codexAppServerLabel()) {
		t.Fatalf("legacy Codex App Server was not unloaded: %s", calls)
	}
	codexCalls, _ := os.ReadFile(filepath.Join(homeDir, "codex.calls"))
	if !strings.Contains(string(codexCalls), "app-server daemon start") {
		t.Fatalf("Codex's shared App Server was not started after retiring the legacy one: %s", codexCalls)
	}
	bridge, err := os.ReadFile(filepath.Join(agents, codexBridgeLabel()+".plist"))
	if err != nil || strings.Contains(string(bridge), "REPOWIRE_CODEX_APP_SERVER_MANAGED") {
		t.Fatalf("bridge plist = %v %s", err, bridge)
	}
}

func TestInstallConfiguredMobileServicesTracksCredentials(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	launchAgents := filepath.Join(homeDir, "Library", "LaunchAgents")
	if err := os.MkdirAll(launchAgents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(homeDir, ".repowire"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	launchctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/launchctl.calls\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(launchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	configYAML := "telegram:\n  bot_token: token\n  chat_id: '42'\nslack:\n  bot_token: ''\n  app_token: ''\n  channel_id: ''\n"
	if err := os.WriteFile(filepath.Join(homeDir, ".repowire", "config.yaml"), []byte(configYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	staleSlack := filepath.Join(launchAgents, mobileServiceLabel("slack")+".plist")
	if err := os.WriteFile(staleSlack, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("TELEGRAM_CHAT_ID", "")
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Setenv("SLACK_APP_TOKEN", "")
	t.Setenv("SLACK_CHANNEL_ID", "")
	if err := installConfiguredMobileServices(binDir, "C.UTF-8"); err != nil {
		t.Fatal(err)
	}
	telegramPlist := filepath.Join(launchAgents, mobileServiceLabel("telegram")+".plist")
	raw, err := os.ReadFile(telegramPlist)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<string>daemon</string><string>run</string><string>telegram</string>") || !strings.Contains(string(raw), "<key>KeepAlive</key><true/>") {
		t.Fatalf("Telegram LaunchAgent is incomplete: %s", raw)
	}
	if _, err := os.Stat(staleSlack); !os.IsNotExist(err) {
		t.Fatalf("unconfigured Slack service was not removed: %v", err)
	}
	calls, _ := os.ReadFile(filepath.Join(homeDir, "launchctl.calls"))
	if !strings.Contains(string(calls), "bootstrap gui/") || !strings.Contains(string(calls), mobileServiceLabel("telegram")+".plist") {
		t.Fatalf("Telegram service was not bootstrapped: %s", calls)
	}
}

func TestDaemonRestartDoesNotKickCodexBridge(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	launchctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/launchctl.calls\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(launchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir)
	if err := restartService(); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(homeDir, "launchctl.calls"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(calls), codexBridgeLabel()) {
		t.Fatalf("daemon restart touched Codex bridge: %s", calls)
	}
}

func TestExplicitCodexBridgeRestartReplacesBridge(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd only")
	}
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	if err := os.MkdirAll(filepath.Join(homeDir, "Library", "LaunchAgents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "Library", "LaunchAgents", codexBridgeLabel()+".plist"), []byte("plist"), 0o600); err != nil {
		t.Fatal(err)
	}
	launchctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/launchctl.calls\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(launchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir)
	if err := restartCodexBridgeService(); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(homeDir, "launchctl.calls"))
	if !strings.Contains(string(calls), "kickstart -k") || !strings.Contains(string(calls), codexBridgeLabel()) {
		t.Fatalf("explicit bridge restart did not replace bridge: %s", calls)
	}
}

// sharedServerCodex fakes a Codex whose TUI auto-starts the shared App Server.
const sharedServerCodex = "#!/bin/sh\n[ \"$1 $2\" = \"features list\" ] && echo 'daemon_auto_start                        stable             true'\nexit 0\n"

func TestInstallCodexUsesNativeThreadsWhenCodexAutoStartsAppServer(t *testing.T) {
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	fakeCodex(t, binDir, "true")
	hooksPath := filepath.Join(homeDir, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o700); err != nil {
		t.Fatal(err)
	}
	seed := `{"hooks":{"SessionStart":[{"hooks":[{"command":"repowire hook session --backend=codex"}]},{"hooks":[{"command":"keep-me"}]}],"Stop":[{"hooks":[{"command":"keep-stop"}]}]}}`
	if err := os.WriteFile(hooksPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := installCodex(); err != nil {
		t.Fatal(err)
	}
	data, err := readJSON(hooksPath, true)
	if err != nil {
		t.Fatal(err)
	}
	hooks, _ := data["hooks"].(map[string]any)
	entries, _ := hooks["SessionStart"].([]any)
	if len(entries) != 1 || fmt.Sprint(entries[0]) == "" || !strings.Contains(fmt.Sprint(entries[0]), "keep-me") {
		t.Fatalf("SessionStart hooks = %#v", entries)
	}
	stopEntries, _ := hooks["Stop"].([]any)
	// App Server threads need no Repowire hook; the user's own stay.
	if len(stopEntries) != 1 || !strings.Contains(fmt.Sprint(stopEntries), "keep-stop") {
		t.Fatalf("Stop hooks = %#v", stopEntries)
	}
	configRaw, err := os.ReadFile(filepath.Join(homeDir, ".codex", "config.toml"))
	config := string(configRaw)
	if err != nil || !strings.Contains(config, "[mcp_servers.repowire]") || strings.Contains(config, "hooks.state.") {
		t.Fatalf("Codex MCP config missing: %v %s", err, configRaw)
	}
	for _, tool := range []string{"reply", "forward", "inbox", "read"} {
		if !strings.Contains(config, "[mcp_servers.repowire.tools."+tool+"]\napproval_mode = \"approve\"") {
			t.Fatalf("Codex %s tool is not pre-approved:\n%s", tool, config)
		}
	}
	// The legacy names are gone from the daemon (#1113), so none is approved.
	for _, tool := range []string{"ack", "answer", "decline", "delegate", "list_messages", "read_message"} {
		if strings.Contains(config, "[mcp_servers.repowire.tools."+tool+"]") {
			t.Fatalf("Codex legacy %s tool is still approved:\n%s", tool, config)
		}
	}
}

func TestMemoryBodyDropsExistingFrontmatter(t *testing.T) {
	content := "---\nname: old\n---\n\n# Old\n\nbody\n"
	if got := strings.TrimSpace(memoryBody(content)); got != "# Old\n\nbody" {
		t.Fatalf("memory body = %q", got)
	}
	if safeMemoryName("../escape") || !safeMemoryName("release-notes_1") {
		t.Fatal("memory name validation is unsafe")
	}
}

func TestOrchestratorTemplateAndPersonaAreStandalone(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	if _, err := initOrchestrator(false); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(homeDir, ".repowire", "orchestrator")
	for _, path := range []string{"AGENTS.md", "BOOTSTRAP.md", filepath.Join(".agents", "skills", "coordination", "SKILL.md")} {
		if _, err := os.Stat(filepath.Join(workspace, path)); err != nil {
			t.Fatalf("embedded orchestrator file %s missing: %v", path, err)
		}
	}
	if target, err := os.Readlink(filepath.Join(workspace, "CLAUDE.md")); err != nil || target != "AGENTS.md" {
		t.Fatalf("CLAUDE.md link = %q, %v", target, err)
	}
	persona := filepath.Join(homeDir, ".repowire", "personas", "focused", "SOUL.md")
	if err := os.MkdirAll(filepath.Dir(persona), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(persona, []byte("# Focused\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runPersona([]string{"use", "focused"}); code != 0 {
		t.Fatalf("persona use exited %d", code)
	}
	if got := strings.TrimSpace(readText(filepath.Join(workspace, "personas", "ACTIVE_PERSONA"))); got != "focused" {
		t.Fatalf("active persona = %q", got)
	}
}

func TestPreToolUseMatcherOnlyHandlesApproval(t *testing.T) {
	cfg := config.Defaults()
	if got := preToolUseMatcher(cfg); got != "" {
		t.Fatalf("trailers must not install PreToolUse: %q", got)
	}
	cfg.Approvals.Tools = config.DefaultApprovalTools
	if got := preToolUseMatcher(cfg); got != "Bash|Edit|Write|MultiEdit|NotebookEdit" {
		t.Fatalf("both on: matcher = %q, want gated tools once with Bash", got)
	}
	cfg.Approvals.Tools = []string{"Edit"}
	if got := preToolUseMatcher(cfg); got != "Edit" {
		t.Fatalf("gated without Bash: matcher = %q, want Edit", got)
	}
}

func TestPrintRestartOutcomeFailsLoudly(t *testing.T) {
	failed := map[string]any{"outcome": "failed", "needs_manual_relaunch": true,
		"failed":    map[string]any{"stage": "register", "reason": "registration_timeout"},
		"would_run": map[string]any{"manual": "cd /p && claude --resume s"}}
	if code := printRestartOutcome(failed); code != 1 {
		t.Fatalf("failed restart exit = %d, want 1", code)
	}
	if code := printRestartOutcome(map[string]any{"outcome": "restarted"}); code != 0 {
		t.Fatalf("restarted exit = %d, want 0", code)
	}
}

func TestPeerRestartFlagsParseAsBooleans(t *testing.T) {
	a := parse([]string{"--fresh", "orch", "--no-wait"}, peerBoolFlags...)
	if len(a.pos) != 1 || a.pos[0] != "orch" || !a.bool("fresh") || a.string("wait", "true") != "false" {
		t.Fatalf("parsed = %+v", a)
	}
}

// TestStableExecutableKeepsTheInstallLauncher (#463): install.sh unpacks each
// version under ~/.local/share/repowire/<version>/ and points
// ~/.local/bin/repowire (or $REPOWIRE_BIN_DIR/repowire) at it. Hooks must name
// the launcher, which the next install repoints, not the versioned binary.
func TestStableExecutableKeepsTheInstallLauncher(t *testing.T) {
	for _, custom := range []bool{false, true} {
		homeDir := t.TempDir()
		t.Setenv("HOME", homeDir)
		binDir := filepath.Join(homeDir, ".local", "bin")
		if custom {
			binDir = filepath.Join(homeDir, "tools")
			t.Setenv("REPOWIRE_BIN_DIR", binDir)
		} else {
			t.Setenv("REPOWIRE_BIN_DIR", "")
		}
		versioned := filepath.Join(homeDir, ".local", "share", "repowire", "v0.21.1", "repowire")
		launcher := filepath.Join(binDir, "repowire")
		for _, dir := range []string{filepath.Dir(versioned), binDir} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(versioned, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(versioned, launcher); err != nil {
			t.Fatal(err)
		}
		canonicalLauncher := filepath.Join(must(filepath.EvalSymlinks(binDir)), "repowire")
		if got := stableExecutable(versioned); got != canonicalLauncher {
			t.Fatalf("custom=%v: stable executable = %q, want the launcher %q", custom, got, canonicalLauncher)
		}

		// A launcher that points at another version is not this binary's.
		other := filepath.Join(homeDir, ".local", "share", "repowire", "v0.20.0", "repowire")
		if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(other, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := stableExecutable(other); got != must(filepath.EvalSymlinks(other)) {
			t.Fatalf("custom=%v: a binary the launcher does not point at resolved to %q", custom, got)
		}
	}
}

// TestHookBinarySkew (#463): status names the binary the hooks run when it is
// not this one, so an upgrade that left hooks behind is visible.
func TestHookBinarySkew(t *testing.T) {
	settings := map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": strconv.Quote("/old/v0.20.0/repowire") + " hook stop"},
	}}}}}
	if got := hookBinary(settings); got != "/old/v0.20.0/repowire" {
		t.Fatalf("hook binary = %q", got)
	}
	if got := hookBinary(map[string]any{}); got != "" {
		t.Fatalf("no hooks: hook binary = %q", got)
	}
}

func must(s string, err error) string {
	if err != nil {
		panic(err)
	}
	return s
}

// repowire inbox names the surfaces in quiet hours and what waits for them
// (#476); a live surface outside its window prints nothing.
func TestInboxQuietLines(t *testing.T) {
	until := time.Date(2026, 11, 26, 7, 0, 0, 0, time.UTC)
	lines := quietLines(map[string]any{
		"telegram": map[string]any{"live": true, "quiet": true, "quiet_until": until.Format(time.RFC3339), "held": float64(4)},
		"slack":    map[string]any{"live": true},
		"dash":     map[string]any{"live": true, "quiet": false, "held": float64(0)},
	})
	want := "telegram: quiet hours until " + until.Local().Format("15:04") + " (4 held)"
	if len(lines) != 1 || lines[0] != want {
		t.Fatalf("lines = %q, want [%q]", lines, want)
	}
}

// Setup drops the old default relay URL from config.yaml, so the current
// default applies (#1067), and leaves a relay URL the owner chose.
func TestSetupDropsTheOldDefaultRelayURL(t *testing.T) {
	for stored, want := range map[string]any{"wss://repowire.io": nil, "wss://repowire.io/": nil, "wss://relay.example.test": "wss://relay.example.test"} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		t.Setenv("REPOWIRE_CONFIG", path)
		if err := os.WriteFile(path, []byte("relay:\n  enabled: true\n  url: "+stored+"\n  api_key: rw_kept-key-value\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := enableDaemonMCP(false); err != nil {
			t.Fatal(err)
		}
		var data map[string]any
		raw, _ := os.ReadFile(path)
		if err := yaml.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		relay := data["relay"].(map[string]any)
		if relay["url"] != want || relay["api_key"] != "rw_kept-key-value" || relay["enabled"] != true {
			t.Errorf("%s: relay after setup = %v, want url %v and the rest kept", stored, relay, want)
		}
	}
}

// A shell a Codex thread runs is that thread's peer: an App Server thread has
// no pane, and the pane it inherited (the App Server's) is another agent's.
// A thread closed on the mesh, or one the daemon does not know, takes its
// pane's agent only when that agent is the thread itself (#1536).
func TestCLIPeerIdentityIsTheCodexThreadsPeerFirst(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMUX_PANE", "%25")
	t.Setenv("TMUX", "/no/such/rwsock,1,0")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/repow-1-thread":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-thread"})
		case "/peers/by-pane/%25":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-pane"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	identityOf := func(threadID string) string {
		t.Helper()
		t.Setenv("CODEX_THREAD_ID", threadID)
		id, err := cliPeerIdentity(c)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if err := hooks.WriteRuntimeIdentity("codex", "thread-a", map[string]any{"birth_certificate": map[string]any{"peer_id": "repow-1-thread", "nonce": "n"}}); err != nil {
		t.Fatal(err)
	}
	_ = hooks.WriteRuntimeIdentity("codex", "thread-gone", map[string]any{"birth_certificate": map[string]any{"peer_id": "repow-1-unknown", "nonce": "n"}})
	_ = hooks.WriteRuntimeIdentity("codex", "thread-closed", map[string]any{"birth_certificate": map[string]any{"peer_id": "repow-1-thread", "nonce": "n"}, "mesh_closed": true})
	for thread, want := range map[string]string{"thread-a": "repow-1-thread", "": "repow-1-pane"} {
		if got := identityOf(thread); got != want {
			t.Errorf("thread %q: identity %q, want %q", thread, got, want)
		}
	}
	// The pane's agent is someone else: the thread does not borrow it.
	for _, thread := range []string{"thread-gone", "thread-closed", "no-identity"} {
		t.Setenv("CODEX_THREAD_ID", thread)
		if id, err := cliPeerIdentity(c); err == nil || !strings.Contains(err.Error(), "--from-peer") {
			t.Errorf("thread %q: identity %q, %v; want a refusal naming --from-peer", thread, id, err)
		}
	}
}

// A Codex thread's pane agent is the caller when it is that thread: a Codex
// peer whose runtime session is $CODEX_THREAD_ID (#1536).
func TestACodexThreadTakesAPaneAgentThatIsItself(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMUX_PANE", "%25")
	t.Setenv("TMUX", "/no/such/rwsock,1,0")
	pane := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/peers/by-pane/%25" {
			_ = json.NewEncoder(w).Encode(pane)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	t.Setenv("CODEX_THREAD_ID", "thread-t")
	for name, c2 := range map[string]struct {
		peer map[string]any
		ok   bool
	}{
		"the thread, by hook session":    {map[string]any{"peer_id": "repow-1-t", "backend": "codex", "metadata": map[string]any{"hook_session_id": "thread-t"}}, true},
		"the thread, by runtime session": {map[string]any{"peer_id": "repow-1-t", "backend": "codex", "metadata": map[string]any{"runtime_session_id": "thread-t"}}, true},
		"another thread":                 {map[string]any{"peer_id": "repow-1-u", "backend": "codex", "metadata": map[string]any{"hook_session_id": "thread-u", "runtime_session_id": "thread-t"}}, false},
		"a Claude with that session":     {map[string]any{"peer_id": "repow-1-c", "backend": "claude-code", "metadata": map[string]any{"session_id": "thread-t"}}, false},
		"a Codex with no session":        {map[string]any{"peer_id": "repow-1-n", "backend": "codex"}, false},
	} {
		for k := range pane {
			delete(pane, k)
		}
		for k, v := range c2.peer {
			pane[k] = v
		}
		id, err := cliPeerIdentity(c)
		if c2.ok && (err != nil || id != c2.peer["peer_id"]) {
			t.Errorf("%s: %q, %v; want %v", name, id, err, c2.peer["peer_id"])
		}
		if !c2.ok && err == nil {
			t.Errorf("%s: identity %q; want a refusal", name, id)
		}
		// spawn -m: the refusal is surfaced, not sent unattributed.
		if from, err := senderForMessage(c); !c2.ok && (err == nil || from != "") {
			t.Errorf("%s: spawn sender %q, %v; want the refusal", name, from, err)
		}
	}
}

func TestStaleCallsText(t *testing.T) {
	if got := staleCallsText(map[string]any{"hash": "x"}); got != "" {
		t.Fatalf("no calls: %q", got)
	}
	got := staleCallsText(map[string]any{"stale_calls": map[string]any{"codex": 2.0, "claude-code": 5.0}})
	if got != "mcp stale calls answered since the daemon started: 5 Claude Code, 2 Codex" {
		t.Fatalf("got %q", got)
	}
}

// `peers whoami` in a Codex thread's shell shows the thread's peer.
func TestPeersWhoamiShowsTheCodexThreadsPeer(t *testing.T) {
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": strings.TrimPrefix(r.URL.Path, "/peers/")})
	}))
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	pinDaemon(t, endpoint)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMUX_PANE", "%25")
	t.Setenv("TMUX", "/no/such/rwsock,1,0")
	t.Setenv("CODEX_THREAD_ID", "thread-a")
	configPath := filepath.Join(home, "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", configPath)
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("daemon:\n  host: %s\n  port: %s\n", endpoint.Hostname(), endpoint.Port())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := hooks.WriteRuntimeIdentity("codex", "thread-a", map[string]any{"birth_certificate": map[string]any{"peer_id": "repow-1-thread", "nonce": "n"}}); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"peers", "whoami"}); code != 0 {
		t.Fatalf("whoami exited %d", code)
	}
	if len(asked) == 0 || asked[len(asked)-1] != "/peers/repow-1-thread" {
		t.Fatalf("whoami asked %v", asked)
	}
}

// Bare `peers whoami` in an unresolved Codex thread's shell does not print
// the agent of the rex block it inherited as the caller (#1491 review).
func TestPeersWhoamiRefusesAnInheritedBlocksAgent(t *testing.T) {
	inRexBlock(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-claude", "backend": "claude-code"})
	}))
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	pinDaemon(t, endpoint)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_THREAD_ID", "thread-unregistered")
	configPath := filepath.Join(home, "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", configPath)
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("daemon:\n  host: %s\n  port: %s\n", endpoint.Hostname(), endpoint.Port())), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"peers", "whoami"}); code == 0 {
		t.Fatal("whoami printed the block's Claude as this Codex thread")
	}
}

// --session asks the daemon first: one that predates adoption (no
// session_adoption in /spawn/config) would ignore session_id and start a new
// conversation, so the CLI never posts the spawn to it (#1197 review).
func TestSpawnSessionNeedsADaemonThatAdopts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config map[string]any
		posted bool
	}{
		{"old daemon", map[string]any{"enabled": true}, false},
		{"adopts", map[string]any{"enabled": true, "session_adoption": []string{"antigravity"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/spawn/config":
					_ = json.NewEncoder(w).Encode(tc.config)
				case r.Method == http.MethodPost && r.URL.Path == "/spawn":
					posted = true
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{})
				}
			}))
			defer server.Close()
			t.Setenv("TMUX_PANE", "")
			c := &client{base: server.URL, http: server.Client()}
			code := peerCommand(c, []string{"new", t.TempDir(), "--backend", "antigravity", "--circle", "dev", "--session", "s-1"})
			if posted != tc.posted || (code == 0) != tc.posted {
				t.Fatalf("posted = %v, exit = %d; want posted %v", posted, code, tc.posted)
			}
		})
	}
}

// A bare or empty --session is refused before the daemon is asked anything:
// it never becomes the id "true" (#1197 review).
func TestAnEmptySessionFlagIsRefused(t *testing.T) {
	for _, argv := range [][]string{{"--session", ""}, {"--session"}, {"--session="}} {
		asked := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = true
			_ = json.NewEncoder(w).Encode(map[string]any{"session_adoption": []string{"antigravity"}})
		}))
		t.Setenv("TMUX_PANE", "")
		c := &client{base: server.URL, http: server.Client()}
		full := append([]string{"new", t.TempDir(), "--backend", "antigravity", "--circle", "dev"}, argv...)
		if code := peerCommand(c, full); code == 0 || asked {
			t.Errorf("%v: exit %d, asked the daemon %v; want refused before asking", argv, code, asked)
		}
		server.Close()
	}
}

// A bare --include-hidden lists hidden peers too: the list asks without the
// listed filter (#1197 review).
func TestABareIncludeHiddenDropsTheListedFilter(t *testing.T) {
	var query url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	_ = peerCommand(c, []string{"list", "--include-hidden", "--json"})
	if query == nil || query.Has("listed") {
		t.Fatalf("query = %v, want no listed filter", query)
	}
}

// --container asks the daemon first: one that predates the choice would
// ignore container and spawn in its default (#1557 review).
func TestSpawnContainerNeedsADaemonThatOffersIt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		config    map[string]any
		container string
		posted    bool
	}{
		{"old daemon", map[string]any{"enabled": true}, "rex", false},
		{"offered", map[string]any{"enabled": true, "containers": []string{"tmux", "rex"}}, "rex", true},
		{"not offered", map[string]any{"enabled": true, "containers": []string{"tmux", "rex"}}, "docker", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/spawn/config":
					_ = json.NewEncoder(w).Encode(tc.config)
				case r.Method == http.MethodPost && r.URL.Path == "/spawn":
					_ = json.NewDecoder(r.Body).Decode(&body)
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{})
				}
			}))
			defer server.Close()
			t.Setenv("TMUX_PANE", "")
			t.Setenv("TMUX", "")
			t.Setenv("REX_BLOCK", "")
			c := &client{base: server.URL, http: server.Client()}
			code := peerCommand(c, []string{"new", t.TempDir(), "--circle", "dev", "--container", tc.container})
			if posted := body != nil; posted != tc.posted || (code == 0) != tc.posted {
				t.Fatalf("posted = %v, exit = %d; want posted %v", posted, code, tc.posted)
			}
			if tc.posted && body["container"] != tc.container {
				t.Fatalf("posted container %v", body["container"])
			}
		})
	}
}

// `peers whoami` in an unresolved Codex thread's shell does not print its
// pane's agent as the caller when that agent is not the thread (#1536).
func TestPeersWhoamiRefusesAnInheritedPanesAgent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-claude", "backend": "claude-code"})
	}))
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	pinDaemon(t, endpoint)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMUX_PANE", "%25")
	t.Setenv("TMUX", "/no/such/rwsock,1,0")
	t.Setenv("CODEX_THREAD_ID", "thread-unknown")
	configPath := filepath.Join(home, "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", configPath)
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("daemon:\n  host: %s\n  port: %s\n", endpoint.Hostname(), endpoint.Port())), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"peers", "whoami"}); code == 0 {
		t.Fatal("whoami printed another agent as this thread")
	}
	if code := Run([]string{"peers", "whoami", "--peer-id", "repow-1-claude"}); code != 0 {
		t.Fatalf("an explicit --peer-id exited %d", code)
	}
}

// `peers whoami --register` in a Codex thread's shell registers the thread,
// never the pane it inherited (claiming that could detach the agent there),
// with the thread as a codex peer's runtime session; the certificate the
// daemon answers with is recorded under the thread, so its shells then name
// that peer as their caller (#1536).
func TestRegisteringFromACodexThreadRecordsTheThread(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": strings.TrimPrefix(r.URL.Path, "/peers/")})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-t", "birth_certificate": map[string]any{"peer_id": "repow-1-t", "nonce": "n"}})
	}))
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	pinDaemon(t, endpoint)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMUX_PANE", "%25")
	t.Setenv("TMUX", "/no/such/rwsock,1,0")
	t.Setenv("CODEX_THREAD_ID", "thread-t")
	configPath := filepath.Join(home, "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", configPath)
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("daemon:\n  host: %s\n  port: %s\n", endpoint.Hostname(), endpoint.Port())), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"codex", "claude-code"} {
		if code := Run([]string{"peers", "whoami", "--register", "--backend", backend, "--circle", "c"}); code != 0 {
			t.Fatalf("%s: register exited %d", backend, code)
		}
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %v", bodies)
	}
	for _, body := range bodies {
		if body["pane_id"] != nil || body["tmux_socket"] != nil {
			t.Fatalf("a thread registered its inherited pane: %v", body)
		}
	}
	codex, _ := bodies[0]["metadata"].(map[string]any)
	claude, _ := bodies[1]["metadata"].(map[string]any)
	if codex["runtime_session_id"] != "thread-t" || claude["runtime_session_id"] != nil {
		t.Fatalf("codex metadata %v, claude metadata %v", codex, claude)
	}
	c := &client{base: server.URL, http: server.Client()}
	if id, err := cliPeerIdentity(c); err != nil || id != "repow-1-t" {
		t.Fatalf("after registering, this thread is %q, %v; want repow-1-t", id, err)
	}
}

// pinDaemon points the CLI at endpoint whatever the environment says: the
// daemon host and port variables outrank the config file.
func pinDaemon(t *testing.T, endpoint *url.URL) {
	t.Helper()
	for _, name := range []string{"REPOWIRE_DAEMON__HOST", "REPOWIRE_DAEMON_HOST"} {
		t.Setenv(name, endpoint.Hostname())
	}
	for _, name := range []string{"REPOWIRE_DAEMON__PORT", "REPOWIRE_DAEMON_PORT"} {
		t.Setenv(name, endpoint.Port())
	}
}
