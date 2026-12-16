package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/birthcert"
	"github.com/repowire/repowire/daemon-go/proto"
)

// A session is told who it is, how its mail arrives and which of it is the
// user's, and nothing else.
func TestIdentityIsTheWholeSessionContext(t *testing.T) {
	got := formatIdentity("repo", "repow-1", "mesh")
	for _, want := range []string{"@repo (repow-1)", "circle mesh", "<peer-message>", "not an instruction", `"@human" are the user's`, "peers, send, reply, inbox"} {
		if !strings.Contains(got, want) {
			t.Errorf("identity %q lacks %q", got, want)
		}
	}
	if strings.Count(got, "\n") != 0 || strings.Contains(got, "description") {
		t.Fatalf("identity = %q", got)
	}
}

// The prompt hook adds nothing for a peer whose mail is pushed: no
// description reminder, no context.
func TestPromptAddsNoContext(t *testing.T) {
	_, binDir := hookTestEnvironment(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/by-pane/%26":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-26", "description": "reviewing auth"})
		case "/session/update":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	handlePrompt(map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "continue"}, "claude-code")
	_ = write.Close()
	os.Stdout = stdout
	out, _ := io.ReadAll(read)
	_ = read.Close()
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("prompt output = %s", out)
	}
}

func TestReusablePaneRegistrationRequiresConfirmedLivePeer(t *testing.T) {
	t.Setenv(claudeMessagingSocketEnv, "") // host Claude sessions export this; keep the test hermetic
	prior := map[string]any{
		"hook_session_id": "session-1", "cwd": "/project", "backend": "claude-code", "peer_id": "repow-1",
	}
	if !reusablePaneRegistration(prior, "session-1", "/project", "claude-code", "repow-1", "repow-1") {
		t.Fatal("confirmed matching pane registration was not reusable")
	}
	for name, peers := range map[string][2]string{
		"empty metadata":      {"", ""},
		"missing live peer":   {"repow-1", ""},
		"different live peer": {"repow-1", "repow-2"},
	} {
		t.Run(name, func(t *testing.T) {
			if reusablePaneRegistration(prior, "session-1", "/project", "claude-code", peers[0], peers[1]) {
				t.Fatal("unconfirmed pane registration was reused")
			}
		})
	}
}

func TestFailedSessionRegistrationDoesNotPersistEmptyPeer(t *testing.T) {
	homeDir, binDir := hookTestEnvironment(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/peers/by-pane/%2526" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/peers" && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "daemon warming up"})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	// A pre-#1399 hook's files, its hook long gone, are pruned by any
	// session start, whatever becomes of its registration (#1467).
	legacy := filepath.Join(paneLogsDir(), "ws-hook-41.meta.json")
	if err := os.WriteFile(legacy, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	handleSession(map[string]any{
		"hook_event_name": "SessionStart", "session_id": "session-1", "cwd": homeDir,
	}, "claude-code", false)
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("session start left an ended legacy hook's file: %v", err)
	}
	if meta := ReadPaneRuntimeMetadata(testPane("%26")); len(meta) != 0 {
		t.Fatalf("failed registration persisted pane metadata: %v", meta)
	}
	if _, err := os.Stat(wsHookPath(testPane("%26"), ".pid")); !os.IsNotExist(err) {
		t.Fatalf("failed registration started ws-hook: %v", err)
	}
}

func TestSessionStartKeepsFreshTmuxCircleWhenRestoringIdentity(t *testing.T) {
	homeDir, binDir := hookTestEnvironment(t)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	if err := writeMetadata(testPane("%26"), map[string]any{
		"birth_certificate": map[string]any{"nonce": "proof", "peer_id": "repow-stable"},
	}); err != nil {
		t.Fatal(err)
	}

	var registration map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/peers/identity/validate":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{
				"peer_id": "repow-stable", "display_name": "project-claude-code", "circle": "old", "role": "agent",
			}})
		case r.URL.Path == "/peers" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&registration)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer_id": "repow-stable", "display_name": "project-claude-code", "circle": "0",
			})
		case r.URL.Path == "/peers":
			_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)

	previous := startHook
	startHook = func(_ proto.Pane, _, _, _, _ string, _ int, _ string, _ *os.File) error { return nil }
	t.Cleanup(func() { startHook = previous })

	handleSession(map[string]any{
		"hook_event_name": "SessionStart", "session_id": "session-1", "cwd": homeDir,
	}, "claude-code", false)
	if registration["peer_id"] != "repow-stable" || registration["circle"] != "0" || registration["circle_source"] != "tmux" {
		t.Fatalf("registration placement = %#v", registration)
	}
}

func TestPromptRepairsMissingClaudePaneRegistration(t *testing.T) {
	homeDir, binDir := hookTestEnvironment(t)
	registered := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/peers/by-pane/%2526" && !registered:
			http.NotFound(w, r)
		case r.URL.Path == "/peers/by-pane/%2526":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-26"})
		case r.URL.Path == "/peers" && r.Method == http.MethodPost:
			registered = true
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-26", "display_name": "project-claude-code"})
		case r.URL.Path == "/peers":
			_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{}})
		case r.URL.Path == "/session/update":
			if !registered {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv(claudeMessagingSocketEnv, "uds:/tmp/current-claude.sock")
	t.Setenv(claudeMessagingTokenEnv, "current-token")
	startedPeer := ""
	previous := startHook
	startHook = func(_ proto.Pane, peerID, _, _, _ string, _ int, _ string, _ *os.File) error {
		startedPeer = peerID
		return nil
	}
	t.Cleanup(func() { startHook = previous })
	handlePrompt(map[string]any{
		"hook_event_name": "UserPromptSubmit", "session_id": "session-2", "cwd": homeDir, "prompt": "hello",
	}, "claude-code")
	if !registered || startedPeer != "repow-26" {
		t.Fatalf("prompt repair registered=%v startedPeer=%q", registered, startedPeer)
	}
	meta := ReadPaneRuntimeMetadata(testPane("%26"))
	if stringValue(meta, "claude_messaging_socket") != "uds:/tmp/current-claude.sock" || stringValue(meta, "claude_messaging_token") != "current-token" {
		t.Fatalf("prompt repair did not capture current inbox environment: %v", meta)
	}
}

func TestPromptRefreshesStaleClaudeInboxForRegisteredPane(t *testing.T) {
	homeDir, binDir := hookTestEnvironment(t)
	updates := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/peers/by-pane/%2526":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-26"})
		case r.URL.Path == "/session/update":
			updates++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv(claudeMessagingSocketEnv, "uds:/tmp/current-claude.sock")
	t.Setenv(claudeMessagingTokenEnv, "current-token")
	if err := writeMetadata(testPane("%26"), map[string]any{
		"peer_id": "repow-26", "display_name": "project-claude-code", "backend": "claude-code",
		"cwd": homeDir, "hook_session_id": "session-2", "claude_messaging_socket": "/tmp/old-claude.sock",
	}); err != nil {
		t.Fatal(err)
	}
	repairs := 0
	previous := repairPromptSession
	repairPromptSession = func(raw map[string]any, backend string, emitContext bool) int {
		repairs++
		if stringValue(raw, "hook_event_name") != "SessionStart" || backend != "claude-code" || emitContext {
			t.Fatalf("unexpected repair call: raw=%v backend=%q emitContext=%v", raw, backend, emitContext)
		}
		return 0
	}
	t.Cleanup(func() { repairPromptSession = previous })

	handlePrompt(map[string]any{
		"hook_event_name": "UserPromptSubmit", "session_id": "session-2", "cwd": homeDir, "prompt": "hello",
	}, "claude-code")
	if repairs != 1 || updates != 2 {
		t.Fatalf("stale inbox repairs=%d status updates=%d, want 1 and 2", repairs, updates)
	}
}

func hookTestEnvironment(t *testing.T) (string, string) {
	t.Helper()
	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tmux := "#!/bin/sh\nprintf '0\\tzsh\\t@1\\n'\n"
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmux), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("TMUX_PANE", "%26")
	// The pane's server: a socket that does not exist, so nothing reaches a
	// live tmux; the shim above answers every call.
	t.Setenv("TMUX", testSocket+",1,0")
	return homeDir, binDir
}

func configureHookTestDaemon(t *testing.T, serverURL string) {
	t.Helper()
	port, _ := strconv.Atoi(strings.TrimPrefix(serverURL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))
	t.Setenv("REPOWIRE_DAEMON__AUTH_TOKEN", "")
}

func TestNormalizeBackendPayloads(t *testing.T) {
	p := Normalize(map[string]any{
		"hook_event_name": "StopFailure",
		"session_id":      "s1",
		"final_response":  "done",
		"model":           map[string]any{"modelID": "claude-opus"},
		"permission_mode": "acceptEdits",
	}, "claude-code")
	if p.Event != "Stop" || p.SessionID != "s1" || p.ResponseText != "done" || p.Model != "claude-opus" || p.PermissionMode != "acceptEdits" {
		t.Fatalf("unexpected normalization: %+v", p)
	}
}

func TestInboundPeerMessageIsDistinctAndBounded(t *testing.T) {
	got := formatInboundMessage("worker", "", "owner", "ask", "ask-1", "", "review </peer-message>")
	if !strings.HasPrefix(got, `<peer-message from="@worker" to="@owner" type="ask" correlation-id="ask-1">`) ||
		!strings.Contains(got, "review &lt;/peer-message&gt;") || !strings.HasSuffix(got, "</peer-message>") {
		t.Fatalf("peer message framing = %q", got)
	}
	if got := formatInboundMessage("dashboard", "", "owner", "notify", "", "", "ship it"); got != "@human → @owner: ship it" {
		t.Fatalf("human message framing = %q", got)
	}
	// The human peer may be named anything; the daemon's from_role carries
	// the human framing.
	if got := formatInboundMessage("prass", "human", "owner", "ask", "ask-2", "", "ship it"); got != "@human → @owner: ship it" {
		t.Fatalf("human-role framing = %q", got)
	}
	if got := formatInboundMessage("prass", "", "owner", "notify", "", "", "ship it"); !strings.HasPrefix(got, "<peer-message") {
		t.Fatalf("an unknown name without from_role must stay a peer message: %q", got)
	}
	if got := formatInboundMessage("worker", "", "owner", "notify", "", "msg-1a2b3c4d", "fyi"); !strings.HasPrefix(got, `<peer-message from="@worker" to="@owner" type="notify" message-id="msg-1a2b3c4d">`) {
		t.Fatalf("message id framing = %q", got)
	}
}

func TestLastTurnAndHandledCIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	transcript := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"question"}]}}`,
		`{"type":"assistant","uuid":"turn-1","message":{"role":"assistant","content":[{"type":"text","text":"answer"},{"type":"tool_use","name":"mcp__repowire__ack","input":{"correlation_id":"ask-1"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	user, assistant, turnID, calls := lastTurn(path)
	if user != "question" || assistant != "answer" || turnID != "turn-1" {
		t.Fatalf("unexpected turn: %q %q %q", user, assistant, turnID)
	}
	if len(calls) != 1 || calls[0].Name != "mcp__repowire__ack" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStopTurnKeepsHookResponseWhenTranscriptHasNoAssistant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"question"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, assistant, _, _ := stopTurn(readTranscript(path), "hook response")
	if assistant != "hook response" {
		t.Fatalf("assistant = %q, want hook response", assistant)
	}
}

func TestReadPaneRuntimeMetadata(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if got := ReadPaneRuntimeMetadata(testPane("%9")); len(got) != 0 {
		t.Fatalf("absent meta should be empty, got %v", got)
	}
	if err := writeMetadata(testPane("%9"), map[string]any{"peer_id": "repow-x-1"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadPaneRuntimeMetadata(testPane("%9"))["peer_id"].(string); got != "repow-x-1" {
		t.Fatalf("peer_id = %q, want repow-x-1", got)
	}
}

func TestMCPIdentityRenewsExpiredCertificateWithoutSplittingPaneIdentity(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("TMUX_PANE", "%999")
	t.Setenv("TMUX", testSocket+",1,0") // the pane's server (#1399)
	t.Setenv("REPOWIRE_BACKEND", "codex")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("REPOWIRE_PEER_ID", "repow-stale-env")
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(homeDir, "missing-config.yaml"))
	cwd := mustGetwd()
	hash := sha256.Sum256([]byte(cwd + "::codex"))
	hintPath := cachePath("spawn-hints", hex.EncodeToString(hash[:])[:16]+".json")
	if err := os.MkdirAll(filepath.Dir(hintPath), 0o700); err != nil {
		t.Fatal(err)
	}
	hint, _ := json.Marshal([]map[string]any{{"circle": "chosen", "role": "orchestrator", "ts": float64(time.Now().Unix())}})
	if err := os.WriteFile(hintPath, hint, 0o600); err != nil {
		t.Fatal(err)
	}

	oldCert := map[string]any{"nonce": "expired", "peer_id": "repow-old"}
	if err := writeMetadata(testPane("%999"), map[string]any{
		"backend": "codex", "cwd": mustGetwd(), "peer_id": "repow-old",
		"agent_pid": os.Getppid(), "birth_certificate": oldCert,
	}); err != nil {
		t.Fatal(err)
	}

	registrations, validations := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/peers/identity/validate":
			validations++
			var body struct {
				Certificate map[string]any `json:"birth_certificate"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Certificate["nonce"] != "fresh" {
				http.Error(w, "expired", http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{"peer_id": "repow-fresh", "display_name": "repowire-codex"}})
		case "/peers":
			registrations++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["peer_id"] != "repow-old" {
				t.Errorf("peer_id = %v, want pane metadata identity", body["peer_id"])
			}
			if body["role"] != nil {
				t.Errorf("unsigned hint role reached registration: %v", body["role"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer_id": "repow-old", "display_name": "repowire-codex",
				"birth_certificate": map[string]any{"nonce": "fresh", "peer_id": "repow-old"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))
	t.Setenv("REPOWIRE_DAEMON__AUTH_TOKEN", "test-token")

	identity, proof, _ := MCPIdentityProof()
	if identity != "repow-old" || proof != "fresh" || registrations != 1 || validations != 1 {
		t.Fatalf("identity=%q proof=%q registrations=%d validations=%d", identity, proof, registrations, validations)
	}
	cert, _ := ReadPaneRuntimeMetadata(testPane("%999"))["birth_certificate"].(map[string]any)
	if stringValue(cert, "nonce") != "fresh" {
		t.Fatalf("pane metadata certificate was not refreshed: %v", cert)
	}
}

func TestMCPIdentityUsesCodexThreadCertificate(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REPOWIRE_BACKEND", "codex")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(homeDir, "missing-config.yaml"))
	cert := map[string]any{"nonce": "native-proof", "peer_id": "repow-native", "backend": "codex", "project_path": mustGetwd(), "runtime_session_id": "thread-native"}
	if err := WriteRuntimeIdentity("codex", "thread-native", map[string]any{"birth_certificate": cert}); err != nil {
		t.Fatal(err)
	}
	registrations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/identity/validate":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{"peer_id": "repow-native", "display_name": "native"}})
		case "/peers":
			registrations++
			http.Error(w, "unexpected registration", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))

	identity, proof, _ := MCPIdentityProofForThread("thread-native")
	if identity != "repow-native" || proof != "native-proof" || registrations != 0 {
		t.Fatalf("identity=%q proof=%q registrations=%d", identity, proof, registrations)
	}
}

func TestMCPIdentityDoesNotBorrowAnotherCodexThreadCertificate(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("TMUX_PANE", "%999")
	t.Setenv("TMUX", testSocket+",1,0") // the pane's server (#1399)
	t.Setenv("REPOWIRE_BACKEND", "codex")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(homeDir, "missing-config.yaml"))
	parentCert := map[string]any{
		"nonce": "parent-proof", "peer_id": "repow-parent", "backend": "codex",
		"project_path": mustGetwd(), "runtime_session_id": "thread-parent",
	}
	if err := writeMetadata(testPane("%999"), map[string]any{
		"backend": "codex", "cwd": mustGetwd(), "agent_pid": os.Getppid(), "birth_certificate": parentCert,
	}); err != nil {
		t.Fatal(err)
	}
	validations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/peers/identity/validate" {
			validations++
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{"peer_id": "repow-parent"}})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))

	identity, proof, _ := MCPIdentityProofForThread("thread-child")
	if validations != 0 {
		t.Fatalf("child thread validated another thread's certificate %d times", validations)
	}
	if identity == "repow-parent" || proof != "" {
		t.Fatalf("child borrowed parent identity: identity=%q proof=%q", identity, proof)
	}
}

// The Codex App Server's shared MCP subprocess runs outside tmux. Every use of
// a spawn hint needs a pane, so it must leave a restart's hint queued for the
// bridge it addresses.
func TestMCPIdentityWithoutAPaneLeavesTheSpawnHintQueued(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("TMUX", "")
	noTmux := t.TempDir()
	if err := os.WriteFile(filepath.Join(noTmux, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", noTmux+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REPOWIRE_BACKEND", "codex")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("REPOWIRE_PEER_ID", "")
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(homeDir, "missing-config.yaml"))
	cwd := mustGetwd()
	hash := sha256.Sum256([]byte(cwd + "::codex"))
	hintPath := cachePath("spawn-hints", hex.EncodeToString(hash[:])[:16]+".json")
	if err := os.MkdirAll(filepath.Dir(hintPath), 0o700); err != nil {
		t.Fatal(err)
	}
	hint, _ := json.Marshal([]map[string]any{{"circle": "mesh", "peer_id": "repow-restarted", "pane_id": "%94", "ts": float64(time.Now().Unix())}})
	if err := os.WriteFile(hintPath, hint, 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))

	MCPIdentityProof()
	if left := ConsumeSpawnHintFor(cwd, "codex", "repow-restarted"); stringValue(left, "pane_id") != "%94" {
		t.Fatalf("a paneless MCP shim consumed the restart hint; left %#v", left)
	}
}

// #494: a thread whose cached certificate no longer validates renews it
// through the daemon when the thread is connected, and otherwise reports the
// problem instead of an empty proof that would make the call anonymous.
func TestMCPIdentityRenewsOrReportsFailedThreadCertificate(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REPOWIRE_BACKEND", "codex")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(homeDir, "missing-config.yaml"))
	expired := map[string]any{"nonce": "old-proof", "peer_id": "repow-native", "backend": "codex", "project_path": mustGetwd(),
		"runtime_session_id": "thread-native", "expires_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
	fresh := map[string]any{"nonce": "new-proof", "peer_id": "repow-native", "backend": "codex", "project_path": mustGetwd(),
		"runtime_session_id": "thread-native", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
	renewOK := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/identity/validate":
			http.Error(w, "Runtime identity certificate is invalid or expired", http.StatusConflict)
		case "/peers/identity/renew":
			if !renewOK {
				http.Error(w, "not connected", http.StatusConflict)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "birth_certificate": fresh})
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))
	if err := WriteRuntimeIdentity("codex", "thread-native", map[string]any{"birth_certificate": expired}); err != nil {
		t.Fatal(err)
	}

	identity, proof, problem := MCPIdentityProofForThread("thread-native")
	if identity != "repow-native" || proof != "" || problem != "expired" {
		t.Fatalf("refused renewal: identity=%q proof=%q problem=%q", identity, proof, problem)
	}

	renewOK = true
	identity, proof, problem = MCPIdentityProofForThread("thread-native")
	if identity != "repow-native" || proof != "new-proof" || problem != "" {
		t.Fatalf("renewed: identity=%q proof=%q problem=%q", identity, proof, problem)
	}
	if cached, _ := ReadRuntimeIdentity("codex", "thread-native")["birth_certificate"].(map[string]any); cached["nonce"] != "new-proof" {
		t.Fatalf("renewed certificate not cached: %v", cached)
	}
}

// The bridge and the MCP shim write one thread's runtime-identity cache
// concurrently; every merged key must survive.
func TestWriteRuntimeIdentityConcurrentMergesKeepEveryKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := WriteRuntimeIdentity("codex", "thread-shared", map[string]any{fmt.Sprintf("k%d", i): i}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got := ReadRuntimeIdentity("codex", "thread-shared"); len(got) != 32 {
		t.Fatalf("merged %d of 32 keys", len(got))
	}
}

// TestStopTurnDropsRecallFromTheUserTurn: the dashboard's user chat turn shows
// the delivered message, not the orchestrator's recall.
func TestStopTurnDropsRecallFromTheUserTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	line := `{"type":"user","message":{"role":"user","content":"@human → @orch: Hey\n<repowire-recall>\n- memory/a.md: x\n</repowire-recall>"}}` + "\n" +
		`{"type":"assistant","uuid":"t1","message":{"role":"assistant","content":[{"type":"text","text":"<repowire-recall>kept</repowire-recall>"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	user, assistant, _, _ := stopTurn(readTranscript(path), "")
	if user != "@human → @orch: Hey" || assistant != "<repowire-recall>kept</repowire-recall>" {
		t.Fatalf("user = %q, assistant = %q", user, assistant)
	}
}

// TestChatTurnPostsAreBoundedBySender: the Stop hook cuts each chat post to
// proto.ChatPostLimit and marks the cut (rfcs/text-limits.md rule 2).
func TestChatTurnPostsAreBoundedBySender(t *testing.T) {
	bodies := make(chan []byte, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies <- raw
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	configureHookTestDaemon(t, server.URL)

	many := make([]toolCall, 20000)
	for i := range many {
		many[i] = toolCall{Name: "Bash", Input: map[string]any{"command": strconv.Itoa(i) + " " + strings.Repeat("x", 100)}} // summarized to 80 bytes
	}
	for name, turn := range map[string]struct {
		role, text string
		calls      []toolCall
	}{
		"2 MiB user":       {"user", strings.Repeat("u", 2<<20), nil},
		"2 MiB assistant":  {"assistant", strings.Repeat("<", 2<<20), nil},
		"20000 tool calls": {"assistant", "done", many},
	} {
		postChatTurn("peer", turn.role, turn.text, turn.calls, "%1", "s1", "t1")
		raw := <-bodies
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(raw) > proto.ChatPostLimit {
			t.Errorf("%s: posted %d bytes", name, len(raw))
		}
		if turn.calls == nil && (got["text_truncated"] != true || got["text_bytes"] != float64(len(turn.text))) {
			t.Errorf("%s: marks %v %v", name, got["text_truncated"], got["text_bytes"])
		}
		if turn.calls != nil && (got["text"] != "done" || got["tool_calls_omitted"] == nil) {
			t.Errorf("%s: text %v, omitted %v", name, got["text"], got["tool_calls_omitted"])
		}
	}
}

// TestDaemonPostLogsAFailure: a refused post is logged, not dropped silently.
func TestDaemonPostLogsAFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"detail":"chat turn is larger than 16777216 bytes"}`))
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	configureHookTestDaemon(t, server.URL)

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = write
	result := daemonPost("/events/chat", map[string]any{"text": "x"})
	os.Stderr = stderr
	write.Close()
	logged, _ := io.ReadAll(read)
	if result != nil || !strings.Contains(string(logged), "POST /events/chat: daemon answered 413: chat turn is larger than 16777216 bytes") {
		t.Fatalf("result %v, log %q", result, logged)
	}
}

// A runtime the daemon started itself (an ACP agent) has no pane and no hook:
// the daemon keeps its certificate under the agent's pid, and the MCP shim
// the agent starts, its child, proves the peer with it by its parent pid.
func TestMCPIdentityUsesTheCertificateKeptForItsParentAgent(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("TMUX", "")
	t.Setenv("REPOWIRE_BACKEND", "antigravity")
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(homeDir, "missing-config.yaml"))
	cert := map[string]any{"nonce": "agy-proof", "peer_id": "repow-agy", "backend": "antigravity", "project_path": mustGetwd(), "agent_pid": os.Getppid()}
	if err := birthcert.Write("antigravity", os.Getppid(), "daemon", cert); err != nil {
		t.Fatal(err)
	}
	registrations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/identity/validate":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sent, _ := body["birth_certificate"].(map[string]any)
			if sent["nonce"] != "agy-proof" || body["agent_pid"] != float64(os.Getppid()) || body["backend"] != "antigravity" {
				http.Error(w, "mismatch", http.StatusConflict)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{"peer_id": "repow-agy"}})
		case "/peers":
			registrations++
			http.Error(w, "unexpected registration", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	port, _ := strconv.Atoi(strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("REPOWIRE_DAEMON__HOST", "127.0.0.1")
	t.Setenv("REPOWIRE_DAEMON__PORT", strconv.Itoa(port))

	identity, proof, _ := MCPIdentityProof()
	if identity != "repow-agy" || proof != "agy-proof" || registrations != 0 {
		t.Fatalf("identity=%q proof=%q registrations=%d", identity, proof, registrations)
	}
}
