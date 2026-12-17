package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadMissingConfigUsesDefaults(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load missing: %v", err)
	}
	if cfg.Daemon.Host != defaultHost || cfg.Daemon.Port != defaultPort {
		t.Fatalf("daemon addr = %s:%d, want defaults", cfg.Daemon.Host, cfg.Daemon.Port)
	}
	if !cfg.Daemon.MCPHTTP.RequireAuth {
		t.Fatalf("mcp_http.require_auth default must stay true")
	}
	if cfg.Daemon.CircleBoundary != "session" {
		t.Fatalf("circle boundary = %q, want session", cfg.Daemon.CircleBoundary)
	}
	if cfg.Relay.URL != defaultRelayURL {
		t.Fatalf("relay url = %q, want %q", cfg.Relay.URL, defaultRelayURL)
	}
}

func TestLoadConfigYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	if err := os.WriteFile(path, []byte(`
daemon:
  host: 0.0.0.0
  port: 9999
  circle_boundary: window
  auth_token: secret
  spawn:
    commands:
      claude-code: claude
      codex: codex --dangerously-bypass-approvals-and-sandbox
    allowed_paths:
      - /tmp/work
  mcp_http:
    enabled: true
relay:
  enabled: true
  url: wss://example.test
  api_key: key
telegram:
  bot_token: telegram-file-token
  chat_id: "42"
slack:
  bot_token: slack-file-token
  app_token: slack-file-app-token
  channel_id: C123
`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Daemon.Host != "0.0.0.0" || cfg.Daemon.Port != 9999 || cfg.Daemon.AuthToken != "secret" {
		t.Fatalf("daemon config not loaded: %+v", cfg.Daemon)
	}
	if cfg.Daemon.CircleBoundary != "window" {
		t.Fatalf("circle boundary = %q, want window", cfg.Daemon.CircleBoundary)
	}
	if cfg.Daemon.Spawn.Commands["codex"] == "" || len(cfg.Daemon.Spawn.AllowedPaths) != 1 {
		t.Fatalf("spawn config not loaded: %+v", cfg.Daemon.Spawn)
	}
	if !cfg.Daemon.MCPHTTP.Enabled || !cfg.Daemon.MCPHTTP.RequireAuth {
		t.Fatalf("mcp_http defaults/overrides wrong: %+v", cfg.Daemon.MCPHTTP)
	}
	if !cfg.Relay.Enabled || cfg.Relay.URL != "wss://example.test" || cfg.Relay.APIKey != "key" {
		t.Fatalf("relay config not loaded: %+v", cfg.Relay)
	}
	if cfg.Telegram.BotToken != "telegram-file-token" || cfg.Telegram.ChatID != "42" {
		t.Fatalf("telegram config not loaded: %+v", cfg.Telegram)
	}
	if cfg.Slack.BotToken != "slack-file-token" || cfg.Slack.AppToken != "slack-file-app-token" || cfg.Slack.ChannelID != "C123" {
		t.Fatalf("slack config not loaded: %+v", cfg.Slack)
	}
}

func TestLoadEnvOverridesYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	t.Setenv("REPOWIRE_DAEMON__PORT", "8888")
	t.Setenv("REPOWIRE_DAEMON__CIRCLE_BOUNDARY", "window")
	t.Setenv("REPOWIRE_AUTH_TOKEN", "env-token")
	t.Setenv("REPOWIRE_SPAWN_COMMANDS", `{"codex":"codex"}`)
	t.Setenv("REPOWIRE_SPAWN_ALLOWED_PATHS", "/a,/b")
	t.Setenv("REPOWIRE_API_KEY", "relay-token")
	t.Setenv("REPOWIRE_DAEMON__MCP_HTTP__ENABLED", "true")
	t.Setenv("REPOWIRE_EXPERIMENTS__ACP_BROKER_CLIENT", "true")
	t.Setenv("TELEGRAM_BOT_TOKEN", "telegram-env-token")
	t.Setenv("REPOWIRE_TELEGRAM__CHAT_ID", "99")
	t.Setenv("SLACK_BOT_TOKEN", "slack-env-token")
	t.Setenv("REPOWIRE_SLACK__APP_TOKEN", "slack-env-app-token")
	t.Setenv("SLACK_CHANNEL_ID", "C999")
	if err := os.WriteFile(path, []byte(`
daemon:
  port: 9999
  auth_token: file-token
  spawn:
    commands:
      claude-code: claude
    allowed_paths:
      - /tmp/work
`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Daemon.Port != 8888 || cfg.Daemon.AuthToken != "env-token" {
		t.Fatalf("env override failed: %+v", cfg.Daemon)
	}
	if cfg.Daemon.CircleBoundary != "window" {
		t.Fatalf("circle boundary env override = %q", cfg.Daemon.CircleBoundary)
	}
	if got := cfg.Daemon.Spawn.CommandsJSON(); got != `{"codex":"codex"}` {
		t.Fatalf("commands json = %s", got)
	}
	if len(cfg.Daemon.Spawn.AllowedPaths) != 2 || cfg.Daemon.Spawn.AllowedPaths[1] != "/b" {
		t.Fatalf("allowed paths = %#v", cfg.Daemon.Spawn.AllowedPaths)
	}
	if !cfg.Relay.Enabled || cfg.Relay.APIKey != "relay-token" {
		t.Fatalf("legacy relay key did not enable relay: %+v", cfg.Relay)
	}
	if !cfg.Daemon.MCPHTTP.Enabled || !cfg.Experiments.ACPBrokerClient {
		t.Fatalf("nested boolean env overrides failed: %+v %+v", cfg.Daemon.MCPHTTP, cfg.Experiments)
	}
	if cfg.Telegram.BotToken != "telegram-env-token" || cfg.Telegram.ChatID != "99" {
		t.Fatalf("telegram env overrides failed: %+v", cfg.Telegram)
	}
	if cfg.Slack.BotToken != "slack-env-token" || cfg.Slack.AppToken != "slack-env-app-token" || cfg.Slack.ChannelID != "C999" {
		t.Fatalf("slack env overrides failed: %+v", cfg.Slack)
	}
}

func TestLoadRejectsInvalidCircleBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	if err := os.WriteFile(path, []byte("daemon:\n  circle_boundary: pane\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("invalid circle boundary was accepted")
	}
}

func hasWarning(cfg Config, part string) bool {
	for _, w := range cfg.Warnings {
		if strings.Contains(w, part) {
			return true
		}
	}
	return false
}

// TestLoadMistypedOptionalKeyWarnsAndKeepsTheRest (#427): a type error in an
// optional key is a warning and that key's default, never a failed load, which
// under launchd KeepAlive is a crash loop. Its siblings still load.
func TestLoadMistypedOptionalKeyWarnsAndKeepsTheRest(t *testing.T) {
	cfg, err := tryLoadYAML(t, `
daemon:
  port: 9100
  heartbeat_interval: 45
  spawn:
    commands: [codex]
    allowed_paths: [/work]
  mcp_http:
    enabled: true
    require_auth: maybe
relay:
  enabled: definitely
  url: wss://relay.example
telegram:
  chat_id: [1, 2]
  bot_token: tok
experiments:
  chat_turn_streaming: true
  remote_tool_approval:
    enabled: true
    timeout_seconds: soon
`)
	if err != nil {
		t.Fatalf("a mistyped optional key failed the load: %v", err)
	}
	checks := []struct {
		ok   bool
		what string
	}{
		{cfg.Daemon.Port == 9100 && cfg.Daemon.HeartbeatInterval == 45, "daemon siblings kept"},
		{len(cfg.Daemon.Spawn.Commands) == 0 && len(cfg.Daemon.Spawn.AllowedPaths) == 1, "spawn.commands dropped, allowed_paths kept"},
		{cfg.Daemon.MCPHTTP.Enabled && cfg.Daemon.MCPHTTP.RequireAuth, "mcp_http.enabled kept, require_auth back to its default (true)"},
		{cfg.Relay == Defaults().Relay, "relay is all or nothing: back to its defaults"},
		{cfg.Telegram == (TelegramConfig{}), "telegram is all or nothing: unset"},
		{len(cfg.Approvals.Tools) > 0 && cfg.Approvals.TimeoutSeconds == 45, "remote_tool_approval.timeout_seconds back to default, enabled kept (migrated to approvals)"},
	}
	for _, c := range checks {
		if !c.ok {
			t.Errorf("%s: %+v", c.what, cfg)
		}
	}
	for _, key := range []string{"daemon.spawn.commands", "daemon.mcp_http.require_auth", "relay.enabled", "relay is disabled", "telegram.chat_id", "telegram is disabled", "experiments.remote_tool_approval.timeout_seconds"} {
		if !hasWarning(cfg, key) {
			t.Errorf("no warning names %s: %q", key, cfg.Warnings)
		}
	}
}

// TestLoadCoreKeyErrorsStayFatal: a key the daemon cannot run correctly
// without, a syntax error, or an unreadable daemon block still fails the load
// rather than starting on a silently different address or without its token.
func TestLoadCoreKeyErrorsStayFatal(t *testing.T) {
	for name, body := range map[string]string{
		"port":            "daemon:\n  port: eighty\n",
		"host":            "daemon:\n  host: [a, b]\n",
		"auth_token":      "daemon:\n  auth_token: {a: b}\n",
		"circle_boundary": "daemon:\n  circle_boundary: [session]\n",
		"daemon block":    "daemon: [1, 2]\n",
		"syntax":          "daemon:\n  port: 1\n bad indent: [\n",
	} {
		if _, err := tryLoadYAML(t, body); err == nil {
			t.Errorf("%s: load succeeded", name)
		}
	}
}

// Review #561: decoding key by key must not change a value that loaded before.
// A scalar that reads as a number in YAML keeps its exact text in a string
// field (a leading zero, an octal-looking token).
func TestLoadKeepsScalarTextExactly(t *testing.T) {
	cfg, err := tryLoadYAML(t, "daemon:\n  auth_token: 012345\n  heartbeat_interval: soon\ntelegram:\n  chat_id: 00042\n  bot_token: tok\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Daemon.AuthToken != "012345" || cfg.Telegram.ChatID != "00042" {
		t.Fatalf("auth_token %q chat_id %q; want the text as written", cfg.Daemon.AuthToken, cfg.Telegram.ChatID)
	}
}

// Review #561: a security control that does not decode fails closed. A
// mistyped remote_tool_approval.enabled turns approval on rather than off.
func TestLoadMistypedApprovalFailsClosed(t *testing.T) {
	for name, body := range map[string]string{
		"enabled mistyped": "experiments:\n  remote_tool_approval:\n    enabled: [true]\n",
		"block unreadable": "experiments:\n  remote_tool_approval: [enabled]\n",
	} {
		cfg, err := tryLoadYAML(t, body)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(cfg.Approvals.Tools, DefaultApprovalTools) {
			t.Errorf("%s: approvals %+v; want the default tools held", name, cfg.Approvals)
		}
		if !hasWarning(cfg, "remote_tool_approval") {
			t.Errorf("%s: no warning: %q", name, cfg.Warnings)
		}
	}
}

// Review #561: an experiments block that is not a mapping is an optional
// section like any other, for routing's probe too.
func TestLoadUnreadableExperimentsBlockDegrades(t *testing.T) {
	cfg, err := tryLoadYAML(t, "experiments: []\ndaemon:\n  port: 9101\n")
	if err != nil || cfg.Daemon.Port != 9101 || !hasWarning(cfg, "experiments") {
		t.Fatalf("experiments: [] = %v, port %d, warnings %q", err, cfg.Daemon.Port, cfg.Warnings)
	}
}

// Review #561 round 2: a block that carries credentials is read whole or not
// at all. A relay whose url cannot be read must not send its key to the
// default relay; a bridge whose settings are partly unreadable stays off.
func TestLoadPartlyUnreadableCredentialBlockIsOff(t *testing.T) {
	cfg, err := tryLoadYAML(t, `
relay:
  enabled: true
  url: [wss://private.example]
  api_key: private-secret
telegram:
  bot_token: tok
  chat_id: [1]
slack:
  bot_token: b
  app_token: a
  channel_id: {c: 1}
`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Relay.Enabled || cfg.Relay.APIKey != "" || cfg.Relay.URL != defaultRelayURL {
		t.Errorf("relay = %+v; want the defaults (off, no key)", cfg.Relay)
	}
	if cfg.Telegram != (TelegramConfig{}) || cfg.Slack != (SlackConfig{}) {
		t.Errorf("telegram %+v slack %+v; want both unset", cfg.Telegram, cfg.Slack)
	}
	for _, section := range []string{"relay", "telegram", "slack"} {
		if !hasWarning(cfg, section+" is disabled") {
			t.Errorf("no warning that %s is disabled: %q", section, cfg.Warnings)
		}
	}
}

// Review #561 round 2: nested recovery, and so the approval fail-closed rule,
// sees through YAML aliases.
func TestLoadMistypedApprovalFailsClosedThroughAnAlias(t *testing.T) {
	cfg, err := tryLoadYAML(t, "settings: &exp\n  remote_tool_approval:\n    enabled: [true]\nexperiments: *exp\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Approvals.Tools) == 0 {
		t.Fatalf("approval through an alias = %+v; want tools held", cfg.Approvals)
	}
}

// Review #561 round 3: keys that arrive through a merge key follow the same
// rules as keys written out: a core key still refuses, approval still fails
// closed, and an explicit key beats a merged one.
func TestLoadMergedKeysFollowTheSameRules(t *testing.T) {
	if _, err := tryLoadYAML(t, "daemon:\n  host: 0.0.0.0\n  <<: {auth_token: [secret]}\n"); err == nil {
		t.Error("a mistyped auth_token through a merge key loaded")
	}
	cfg, err := tryLoadYAML(t, "experiments:\n  <<: {remote_tool_approval: {enabled: [true]}}\ndaemon:\n  <<: {port: 9200, heartbeat_interval: soon}\n  port: 9201\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Approvals.Tools) == 0 {
		t.Errorf("approval through a merge key = %+v; want tools held", cfg.Approvals)
	}
	if cfg.Daemon.Port != 9201 || !hasWarning(cfg, "daemon.heartbeat_interval") {
		t.Errorf("port %d warnings %q; want the explicit 9201 and a warning naming the merged key", cfg.Daemon.Port, cfg.Warnings)
	}
}

// Review #561 round 4: a merge that refers back to its own mapping is not
// followed forever.
func TestLoadRecursiveMergeDoesNotLoop(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = tryLoadYAML(t, "daemon: &d\n  port: 9300\n  heartbeat_interval: soon\n  <<: *d\nexperiments: &e\n  <<: *e\n  remote_tool_approval: {enabled: [true]}\n")
		_, _ = tryLoadYAML(t, "daemon:\n  heartbeat_interval: soon\n  <<: &s [*s]\nexperiments:\n  <<: &q [*q]\n  remote_tool_approval: {enabled: [true]}\n")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a recursive merge did not finish loading")
	}
}

// A rejected value never appears in a warning or error: they are logged at
// startup and printed by `repowire config check`, and the value may be a
// credential (a token that YAML reads as a number).
func TestLoadDiagnosticsNeverQuoteRejectedValues(t *testing.T) {
	for name, body := range map[string]string{
		"credential block":  "telegram:\n  bot_token: !!int SECRET_BOT_TOKEN\n  chat_id: \"42\"\n",
		"optional key":      "daemon:\n  heartbeat_interval: !!binary c2VjcmV0LXZhbHVl\n",
		"core key":          "daemon:\n  auth_token: !!int SECRET_AUTH_TOKEN\n",
		"backtick in value": "daemon:\n  auth_token: !!int \"prefix`SECRET_AUTH_TOKEN\"\n",
		"custom tag":        "daemon:\n  auth_token: !SECRET_AUTH_TOKEN {}\n",
		"routing key":       "routing:\n  clef:\n    api_key: !!int SECRET_CLEF_KEY\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadFile(path)
			text := strings.Join(cfg.Warnings, "\n")
			if err != nil {
				text += "\n" + err.Error()
			}
			if text == "" {
				t.Fatal("expected a diagnostic")
			}
			for _, secret := range []string{"SECRET_BOT_TOKEN", "c2VjcmV0LXZhbHVl", "SECRET_AUTH_TOKEN", "SECRET_CLEF_KEY"} {
				if strings.Contains(text, secret) {
					t.Fatalf("diagnostic quotes the rejected value %q:\n%s", secret, text)
				}
			}
		})
	}
}

func TestRetentionDefaultsOverridesAndBadValues(t *testing.T) {
	t.Setenv("REPOWIRE_RETENTION__CONTENT_DAYS", "")
	t.Setenv("REPOWIRE_RETENTION__RECORDS_DAYS", "")
	if cfg := loadYAML(t, "daemon:\n  port: 9100\n"); cfg.Retention != (RetentionConfig{ContentDays: 7, RecordsDays: 180, Copies: 3}) {
		t.Fatalf("defaults = %+v", cfg.Retention)
	}
	if cfg := loadYAML(t, "retention:\n  content_days: 30\n  records_days: 0\n"); cfg.Retention != (RetentionConfig{ContentDays: 30, RecordsDays: 0, Copies: 3}) {
		t.Fatalf("file values = %+v", cfg.Retention)
	}
	t.Setenv("REPOWIRE_RETENTION__CONTENT_DAYS", "14")
	if cfg := loadYAML(t, "retention:\n  content_days: 30\n"); cfg.Retention.ContentDays != 14 {
		t.Fatalf("env override = %+v", cfg.Retention)
	}
	t.Setenv("REPOWIRE_RETENTION__CONTENT_DAYS", "")

	cfg, err := tryLoadYAML(t, "retention:\n  content_days: soon\n  records_days: -1\n")
	if err != nil {
		t.Fatalf("a bad retention value failed the load: %v", err)
	}
	if cfg.Retention != (RetentionConfig{ContentDays: 7, RecordsDays: 180, Copies: 3}) {
		t.Fatalf("bad values not reset to defaults: %+v", cfg.Retention)
	}
	joined := strings.Join(cfg.Warnings, "\n")
	if !strings.Contains(joined, "retention.content_days") || !strings.Contains(joined, "retention.records_days") || strings.Contains(joined, "soon") {
		t.Fatalf("warnings = %q", cfg.Warnings)
	}
}

// A retention shorter than the ask lifetime is honoured as the ask lifetime;
// config says so instead of the sweep raising it silently.
func TestRetentionShorterThanTheAskLifetimeWarns(t *testing.T) {
	t.Setenv("REPOWIRE_RETENTION__CONTENT_DAYS", "")
	t.Setenv("REPOWIRE_RETENTION__RECORDS_DAYS", "")
	cfg := loadYAML(t, "daemon:\n  prune_max_age_hours: 480\nretention:\n  content_days: 10\n  records_days: 0\n")
	warnings := strings.Join(cfg.Warnings, "\n")
	if cfg.Retention.ContentDays != 10 || !strings.Contains(warnings, "retention.content_days (10 days) is shorter than the ask lifetime") || strings.Contains(warnings, "records_days") {
		t.Fatalf("retention %+v, warnings %q", cfg.Retention, cfg.Warnings)
	}
	if cfg := loadYAML(t, "retention:\n  content_days: 2\n"); len(cfg.Warnings) != 0 {
		t.Fatalf("2 days against a 24-hour ask lifetime warned: %q", cfg.Warnings)
	}
}

func TestRetentionCopies(t *testing.T) {
	t.Setenv("REPOWIRE_RETENTION__COPIES", "")
	if cfg := loadYAML(t, "retention:\n  copies: 0\n"); cfg.Retention.Copies != 0 || len(cfg.Warnings) != 0 {
		t.Fatalf("copies 0 (keep all): %+v %q", cfg.Retention, cfg.Warnings)
	}
	if cfg := loadYAML(t, "retention:\n  copies: -2\n"); cfg.Retention.Copies != 3 || !strings.Contains(strings.Join(cfg.Warnings, "\n"), "retention.copies") {
		t.Fatalf("negative copies: %+v %q", cfg.Retention, cfg.Warnings)
	}
	t.Setenv("REPOWIRE_RETENTION__COPIES", "5")
	if cfg := loadYAML(t, "daemon:\n  port: 9100\n"); cfg.Retention.Copies != 5 {
		t.Fatalf("env copies: %+v", cfg.Retention)
	}
}

func TestRetentionRejectsUnrepresentableDays(t *testing.T) {
	t.Setenv("REPOWIRE_RETENTION__RECORDS_DAYS", "")
	for _, value := range []string{".nan", ".inf", "1e12"} {
		t.Setenv("REPOWIRE_RETENTION__CONTENT_DAYS", "")
		cfg, err := tryLoadYAML(t, "retention:\n  content_days: "+value+"\n")
		if err != nil {
			t.Fatalf("%s failed the load: %v", value, err)
		}
		if cfg.Retention.ContentDays != 7 || !strings.Contains(strings.Join(cfg.Warnings, "\n"), "retention.content_days") {
			t.Fatalf("yaml %s: retention %+v, warnings %q", value, cfg.Retention, cfg.Warnings)
		}
	}
	for _, value := range []string{"NaN", "+Inf", "1e12"} {
		t.Setenv("REPOWIRE_RETENTION__CONTENT_DAYS", value)
		cfg := loadYAML(t, "daemon:\n  port: 9100\n")
		if cfg.Retention.ContentDays != 7 {
			t.Fatalf("env %s: retention %+v", value, cfg.Retention)
		}
	}
}

func TestMessageDeliveryDefault(t *testing.T) {
	t.Setenv("REPOWIRE_DAEMON__MESSAGE_DELIVERY", "")
	if cfg := loadYAML(t, "daemon:\n  port: 9100\n"); cfg.Daemon.MessageDelivery != "push" {
		t.Fatalf("default = %q", cfg.Daemon.MessageDelivery)
	}
	if cfg := loadYAML(t, "daemon:\n  message_delivery: pull\n"); cfg.Daemon.MessageDelivery != "pull" {
		t.Fatalf("file value = %q", cfg.Daemon.MessageDelivery)
	}
	t.Setenv("REPOWIRE_DAEMON__MESSAGE_DELIVERY", "pull")
	if cfg := loadYAML(t, "daemon:\n  message_delivery: push\n"); cfg.Daemon.MessageDelivery != "pull" {
		t.Fatalf("env override = %q", cfg.Daemon.MessageDelivery)
	}
	t.Setenv("REPOWIRE_DAEMON__MESSAGE_DELIVERY", "")
	cfg, err := tryLoadYAML(t, "daemon:\n  message_delivery: sideways\n")
	if err != nil {
		t.Fatalf("an unknown mode failed the load: %v", err)
	}
	if cfg.Daemon.MessageDelivery != "push" || !strings.Contains(strings.Join(cfg.Warnings, "\n"), "daemon.message_delivery") || strings.Contains(strings.Join(cfg.Warnings, "\n"), "sideways") {
		t.Fatalf("unknown mode: %q, warnings %q", cfg.Daemon.MessageDelivery, cfg.Warnings)
	}
}

// The code default matches what setup installs: /mcp on, bearer auth required,
// loopback only, no dangerous tools.
func TestDefaultsMountMCPHTTPWithAuth(t *testing.T) {
	m := Defaults().Daemon.MCPHTTP
	if !m.Enabled || !m.RequireAuth || m.AllowUnauthenticatedLocalhost || m.AllowDangerousTools || m.Bind != "localhost-only" {
		t.Fatalf("mcp_http defaults = %+v", m)
	}
}

// experiments.chat_turn_streaming graduated: streaming is always on, and a
// config that still sets the key (either way) loads without a warning.
func TestRetiredChatTurnStreamingKeyLoadsQuietly(t *testing.T) {
	for _, v := range []string{"true", "false"} {
		cfg, err := tryLoadYAML(t, "experiments:\n  chat_turn_streaming: "+v+"\n")
		if err != nil || len(cfg.Warnings) != 0 {
			t.Fatalf("chat_turn_streaming: %s: err %v, warnings %v", v, err, cfg.Warnings)
		}
	}
}

// Retired experiments (git_trailers graduated, swarm_snapshot and
// acp_broker_client removed): a config that still sets them loads, and they
// are ignored. Turning on the removed ACP broker says so.
func TestRetiredExperimentKeysStillLoad(t *testing.T) {
	cfg := loadYAML(t, "experiments:\n  git_trailers: false\n  swarm_snapshot: true\n  acp_broker_client: false\n")
	if len(cfg.Warnings) != 0 {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
	cfg = loadYAML(t, "experiments:\n  acp_broker_client: true\n")
	if len(cfg.Warnings) != 1 || !hasWarning(cfg, "acp_broker_client") {
		t.Fatalf("warnings = %v; want one about acp_broker_client", cfg.Warnings)
	}
}

// approvals is the first-class section: empty by default, read as written,
// failing closed when its tools cannot be read, and set from the environment.
func TestApprovalsSection(t *testing.T) {
	clearApprovalEnv(t)
	if cfg := loadYAML(t, ""); len(cfg.Approvals.Tools) != 0 || cfg.Approvals.TimeoutSeconds != 45 {
		t.Fatalf("default approvals = %+v; want none held, 45s", cfg.Approvals)
	}
	cfg := loadYAML(t, "approvals:\n  tools: [Bash, Write]\n  timeout_seconds: 20\n")
	if !slices.Equal(cfg.Approvals.Tools, []string{"Bash", "Write"}) || cfg.Approvals.TimeoutSeconds != 20 || len(cfg.Warnings) != 0 {
		t.Fatalf("approvals = %+v warnings %q", cfg.Approvals, cfg.Warnings)
	}
	for name, body := range map[string]string{"tools mistyped": "approvals:\n  tools: {Bash: 1}\n", "block unreadable": "approvals: [Bash]\n"} {
		cfg, err := tryLoadYAML(t, body)
		if err != nil || !slices.Equal(cfg.Approvals.Tools, DefaultApprovalTools) || !hasWarning(cfg, "approvals") {
			t.Errorf("%s: err %v approvals %+v warnings %q; want the default tools and a warning", name, err, cfg.Approvals, cfg.Warnings)
		}
	}
	t.Setenv("REPOWIRE_APPROVALS__TOOLS", "Edit,Bash")
	t.Setenv("REPOWIRE_APPROVALS__TIMEOUT_SECONDS", "30")
	if cfg := loadYAML(t, ""); !slices.Equal(cfg.Approvals.Tools, []string{"Edit", "Bash"}) || cfg.Approvals.TimeoutSeconds != 30 {
		t.Fatalf("env approvals = %+v", cfg.Approvals)
	}
}

// The deprecated experiments.remote_tool_approval migrates in memory, with a
// warning, unless approvals is set; disabled, it holds nothing.
func TestLegacyRemoteToolApprovalMigrates(t *testing.T) {
	clearApprovalEnv(t)
	cfg := loadYAML(t, "experiments:\n  remote_tool_approval:\n    enabled: true\n    gated_tools: [Edit]\n    timeout_seconds: 60\n")
	if !slices.Equal(cfg.Approvals.Tools, []string{"Edit"}) || cfg.Approvals.TimeoutSeconds != 60 || !hasWarning(cfg, "experiments.remote_tool_approval is deprecated") {
		t.Fatalf("migrated = %+v warnings %q", cfg.Approvals, cfg.Warnings)
	}
	cfg = loadYAML(t, "experiments:\n  remote_tool_approval:\n    enabled: true\n")
	if !slices.Equal(cfg.Approvals.Tools, DefaultApprovalTools) {
		t.Fatalf("enabled without gated_tools = %+v; want the default tools", cfg.Approvals)
	}
	cfg = loadYAML(t, "experiments:\n  remote_tool_approval:\n    enabled: false\n    gated_tools: [Edit]\n")
	if len(cfg.Approvals.Tools) != 0 || len(cfg.Warnings) != 0 {
		t.Fatalf("disabled = %+v warnings %q; want nothing held, no warning", cfg.Approvals, cfg.Warnings)
	}
	cfg = loadYAML(t, "approvals:\n  tools: []\nexperiments:\n  remote_tool_approval:\n    enabled: true\n")
	if len(cfg.Approvals.Tools) != 0 || len(cfg.Warnings) != 0 {
		t.Fatalf("approvals set = %+v warnings %q; the new section wins", cfg.Approvals, cfg.Warnings)
	}
	t.Setenv("REPOWIRE_EXPERIMENTS__REMOTE_TOOL_APPROVAL__ENABLED", "true")
	if cfg := loadYAML(t, ""); !slices.Equal(cfg.Approvals.Tools, DefaultApprovalTools) {
		t.Fatalf("legacy env = %+v; want the default tools", cfg.Approvals)
	}
}

func clearApprovalEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"REPOWIRE_APPROVALS__TOOLS", "REPOWIRE_APPROVALS__TIMEOUT_SECONDS", "REPOWIRE_EXPERIMENTS__REMOTE_TOOL_APPROVAL__ENABLED",
		"REPOWIRE_EXPERIMENTS__REMOTE_TOOL_APPROVAL__TIMEOUT_SECONDS", "REPOWIRE_EXPERIMENTS__REMOTE_TOOL_APPROVAL__GATED_TOOLS"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

// The default relay URL is the relay's own host. The old default,
// wss://repowire.io, is the landing site, which answers /ws/relay with a 404
// (#1067); a config or environment still holding it gets the relay host and a
// warning. A relay URL the owner chose stays as written.
func TestLegacyRelayURLBecomesTheRelayHost(t *testing.T) {
	const relayHost = "wss://relay.repowire.io"
	for name, c := range map[string]struct{ yaml, env, want string }{
		"no url":           {"", "", relayHost},
		"old default":      {"relay:\n  url: wss://repowire.io\n", "", relayHost},
		"old default, /":   {"relay:\n  url: wss://repowire.io/\n", "", relayHost},
		"old default, env": {"", "wss://repowire.io", relayHost},
		"own relay":        {"relay:\n  url: wss://relay.example.test\n", "", "wss://relay.example.test"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(c.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("REPOWIRE_CONFIG", path)
			t.Setenv("REPOWIRE_RELAY__URL", "")
			t.Setenv("REPOWIRE_RELAY_URL", c.env)
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Relay.URL != c.want {
				t.Fatalf("relay url = %q, want %q", cfg.Relay.URL, c.want)
			}
			warned := strings.Contains(strings.Join(cfg.Warnings, "\n"), "old default")
			if legacy := strings.Contains(c.yaml+c.env, "wss://repowire.io"); warned != legacy {
				t.Fatalf("warned = %v for %q: %q", warned, c.yaml+c.env, cfg.Warnings)
			}
		})
	}
}

// daemon.container picks the plug new spawns go to: tmux unless set, rex when
// asked, and an unknown plug keeps tmux with a warning rather than failing.
func TestDaemonContainer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", path)
	t.Setenv("REPOWIRE_DAEMON__CONTAINER", "")
	for _, tc := range []struct{ yaml, want string }{{"", "tmux"}, {"daemon:\n  container: rex\n", "rex"}, {"daemon:\n  container: screen\n", "tmux"}} {
		if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load()
		if err != nil || cfg.Daemon.Container != tc.want {
			t.Fatalf("%q: container %q err %v, want %q", tc.yaml, cfg.Daemon.Container, err, tc.want)
		}
		warned := slices.ContainsFunc(cfg.Warnings, func(w string) bool { return strings.Contains(w, "daemon.container") })
		if warned != strings.Contains(tc.yaml, "screen") {
			t.Fatalf("%q: warned %v", tc.yaml, warned)
		}
	}
	t.Setenv("REPOWIRE_DAEMON__CONTAINER", "rex")
	if cfg, _ := Load(); cfg.Daemon.Container != "rex" {
		t.Fatalf("env override: %q", cfg.Daemon.Container)
	}
}
