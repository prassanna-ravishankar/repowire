package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/hub"
)

// bakedManifest is the tool manifest an installed plugin carries.
var bakedManifest = regexp.MustCompile(`(?m)^const REPOWIRE_TOOLS: ManifestTool\[\] = (\[.*\]);?$`)

// Setup writes each plugin with the tools this binary's daemon serves, and
// rewrites it whenever that differs: a plugin can never offer a tool /mcp
// does not serve, or miss one it does.
func TestPluginsCarryTheHubsToolManifest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	want, err := hub.AgentToolManifest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)
	for name, target := range map[string]string{
		"opencode": home(".config", "opencode", "plugins", "repowire.ts"),
		"pi":       filepath.Join(t.TempDir(), "repowire.ts"),
	} {
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		// A plugin from an older release is rewritten.
		if err := os.WriteFile(target, []byte("const REPOWIRE_TOOLS: ManifestTool[] = [{\"name\":\"ask\"}]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		changes, err := installPluginAsset(name, target)
		if err != nil || len(changes) != 1 {
			t.Fatalf("%s: install = %v, %v", name, changes, err)
		}
		raw, _ := os.ReadFile(target)
		if strings.Contains(string(raw), toolManifestMarker) {
			t.Fatalf("%s: the installed plugin still has the unbaked marker", name)
		}
		m := bakedManifest.FindStringSubmatch(string(raw))
		if m == nil {
			t.Fatalf("%s: no baked manifest in the installed plugin", name)
		}
		if m[1] != string(wantJSON) {
			t.Fatalf("%s: baked manifest differs from the hub's registration:\n%s\nwant\n%s", name, m[1], wantJSON)
		}
		// The same release installs nothing new.
		if changes, err := installPluginAsset(name, target); err != nil || len(changes) != 0 {
			t.Fatalf("%s: second install = %v, %v", name, changes, err)
		}
	}
}

// The plugins own no tool of their own: every one comes from the manifest,
// so a hand-written tool cannot drift from the daemon.
func TestPluginsDefineNoToolsOfTheirOwn(t *testing.T) {
	for name, asset := range map[string]string{"opencode": opencodePlugin, "pi": piPlugin} {
		if n := strings.Count(asset, toolManifestMarker); n != 1 {
			t.Fatalf("%s has %d manifest markers, want 1", name, n)
		}
		for _, handWritten := range []string{`name: "list_peers"`, `list_peers: tool(`, `ask: tool(`, `name: "ask"`, `"/ack"`, `"/notify"`, `"/kill-peer"`} {
			if strings.Contains(asset, handWritten) {
				t.Errorf("%s still defines a tool by hand (%s)", name, handWritten)
			}
		}
		// The proof is a credential: it goes only into its header.
		if strings.Count(asset, "proof") == 0 || regexp.MustCompile(`(console\.\w+|dbg)\([^)]*proof`).MatchString(asset) {
			t.Errorf("%s logs the identity proof", name)
		}
	}
}

// Every ask and notify a plugin is handed is answered with a delivery_ack,
// and OpenCode prompts the peer's own session through its in-process client:
// no TUI server port, no global prompt box (#1041).
func TestPluginsAckEveryDelivery(t *testing.T) {
	for name, asset := range map[string]string{"opencode": opencodePlugin, "pi": piPlugin} {
		if !strings.Contains(asset, `type: "delivery_ack"`) || strings.Count(asset, "ackDelivery(conn, data, ") != 2 {
			t.Errorf("%s does not ack its ask and notify deliveries", name)
		}
	}
	if strings.Contains(opencodePlugin, "tui/publish") || strings.Contains(opencodePlugin, "serverUrl") || !strings.Contains(opencodePlugin, "session.promptAsync({\n      path: { id: conn.sessionId }") {
		t.Error("opencode must prompt its own session through the plugin client, not the TUI server")
	}
}

// With REPOWIRE_BAKED_PLUGINS_DIR set, the plugins are written there exactly
// as setup installs them, manifest baked in, for CI's strict type check
// against each runtime's own types (cli/assets/plugin-types). Skipped
// otherwise.
func TestWriteBakedPluginsForTheTypeCheck(t *testing.T) {
	dir := os.Getenv("REPOWIRE_BAKED_PLUGINS_DIR")
	if dir == "" {
		t.Skip("REPOWIRE_BAKED_PLUGINS_DIR is not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string]string{"opencode": "opencode.ts", "pi": "pi.ts"} {
		if _, err := installPluginAsset(name, filepath.Join(dir, file)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// A pane id names a pane only within one tmux server, so each plugin sends
// its server's socket wherever it sends its pane: registration and connect;
// and it presents its hook epoch on connect (#1399). The daemon refuses destructive control of a pane whose server it
// does not know.
func TestPluginsSendTheirTmuxServerWithThePane(t *testing.T) {
	for _, name := range []string{"opencode", "pi"} {
		source, err := pluginAsset(name)
		if err != nil {
			t.Fatal(err)
		}
		sends := 0
		for i, line := range strings.Split(source, "\n") {
			if !strings.Contains(line, ".pane_id = tmuxPane") {
				continue
			}
			sends++
			if !strings.Contains(line, ".tmux_socket = tmuxSocket()") {
				t.Fatalf("%s line %d sends a pane without its server: %s", name, i+1, strings.TrimSpace(line))
			}
		}
		if sends != 2 {
			t.Fatalf("%s sends its pane %d times; want registration and connect", name, sends)
		}
		if !strings.Contains(source, `(process.env.TMUX ?? "").split(",")[0]`) {
			t.Fatalf("%s does not take its server from $TMUX", name)
		}
		// It holds an epoch for its peer and pane: the registration's, then the
		// one the daemon confirms, presented on every connect (#1399).
		for _, want := range []string{"conn.hookEpoch = registered.hook_epoch", "conn.hookEpoch = data.hook_epoch", "connectMsg.hook_epoch = conn.hookEpoch"} {
			if !strings.Contains(source, want) {
				t.Fatalf("%s lacks %q", name, want)
			}
		}
	}
}

// Setup bakes the repowire binary it records into the plugins, so Pi claims
// its spawn hint with the same build as the hooks (#1542).
func TestPluginsCarryTheRecordedBinary(t *testing.T) {
	if n := strings.Count(piPlugin, binaryMarker); n != 1 {
		t.Fatalf("pi has %d binary markers, want 1", n)
	}
	source, err := pluginAsset("pi")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(executable())
	if strings.Contains(source, binaryMarker) || !strings.Contains(source, "const REPOWIRE_BINARY: string = "+string(want)+";") {
		t.Fatalf("the installed Pi plugin does not run the recorded binary %s", want)
	}
	if strings.Contains(piPlugin, "spawn-hints") || strings.Contains(piPlugin, "unlinkSync(hintPath)") {
		t.Fatal("Pi still reads the hint queue itself")
	}
}
