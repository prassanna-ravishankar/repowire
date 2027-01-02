package hooks

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/repowire/repowire/daemon-go/birthcert"
	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/internal/fsutil"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
	"github.com/repowire/repowire/daemon-go/tmuxcmd"
)

const (
	hookVersion           = proto.CurrentHookVersion
	paneUnsafeStrikeLimit = 3
	hintTTL               = 5 * time.Minute
)

var shellCommands = map[string]bool{
	"bash": true, "dash": true, "fish": true, "ksh": true, "sh": true,
	"tcsh": true, "zsh": true,
}

type Payload struct {
	Event          string
	SessionID      string
	CWD            string
	TranscriptPath string
	ResponseText   string
	Model          string
	Backend        string
	PermissionMode string
	// SessionTitle is the session's own name when one is set (Claude Code's
	// session_title: -n, /rename or a hook). Absent for an unnamed session.
	SessionTitle string
}

func Normalize(raw map[string]any, backend string) Payload {
	event, _ := raw["hook_event_name"].(string)
	switch event {
	case "StopFailure":
		event = "Stop"
	}
	response := ""
	for _, key := range []string{"prompt_response", "last_assistant_message", "final_response"} {
		if value, ok := raw[key]; ok && value != nil {
			response, _ = value.(string)
			break
		}
	}
	stringField := func(key string) string { value, _ := raw[key].(string); return value }
	return Payload{
		Event: event, SessionID: stringField("session_id"), CWD: stringField("cwd"),
		TranscriptPath: stringField("transcript_path"), ResponseText: response,
		Model: extractModel(raw["model"]), Backend: backend, PermissionMode: stringField("permission_mode"),
		SessionTitle: strings.TrimSpace(stringField("session_title")),
	}
}

func extractModel(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	if m, ok := value.(map[string]any); ok {
		for _, key := range []string{"modelID", "model_id", "id", "name"} {
			if s, ok := m[key].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func readInput() (map[string]any, error) {
	var in map[string]any
	err := json.NewDecoder(os.Stdin).Decode(&in)
	return in, err
}

func printJSON(value any) {
	_ = json.NewEncoder(os.Stdout).Encode(value)
}

func homePath(parts ...string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(append([]string{home}, parts...)...)
}

func cachePath(parts ...string) string {
	return filepath.Join(append([]string{homePath(".cache", "repowire")}, parts...)...)
}

func runtimeIdentityPath(backend, sessionID string) string {
	hash := sha256.Sum256([]byte(backend + "\x00" + sessionID))
	return cachePath("runtime-identities", hex.EncodeToString(hash[:])+".json")
}

// ReadRuntimeIdentity returns bridge-owned runtime proof and setup state. The
// session id only selects a local cache file; identity still requires the
// daemon-minted certificate stored inside it.
func ReadRuntimeIdentity(backend, sessionID string) map[string]any {
	if backend == "" || sessionID == "" {
		return map[string]any{}
	}
	var out map[string]any
	raw, err := os.ReadFile(runtimeIdentityPath(backend, sessionID))
	if err != nil || json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]any{}
	}
	return out
}

// WriteRuntimeIdentity atomically merges bridge-owned runtime proof and setup
// state so certificate refreshes do not repeat one-time context injection.
// The bridge and the MCP shim both write it, so the read-merge-write runs
// under an exclusive file lock and each write uses its own temp file.
func WriteRuntimeIdentity(backend, sessionID string, update map[string]any) error {
	if backend == "" || sessionID == "" {
		return errors.New("backend and runtime session id are required")
	}
	path := runtimeIdentityPath(backend, sessionID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	data := ReadRuntimeIdentity(backend, sessionID)
	for key, value := range update {
		data[key] = value
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(raw)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

func paneLogsDir() string { return birthcert.Dir() }

// wsHookPath is where pane keeps its local hook state, by proto.PaneToken: a
// pane on another tmux server, even one with the same number, has its own
// files (#1399). "" for a pane with no token (its server or id unknown),
// which has no pane-scoped state. Files named by a bare pane number, from
// hooks before #1399, are never read, written or removed.
func wsHookPath(pane proto.Pane, suffix string) string {
	token := proto.PaneToken(pane)
	if token == "" {
		return ""
	}
	return filepath.Join(paneLogsDir(), "ws-hook-"+token+suffix)
}

// WSHookMetaPath is pane's metadata file, or "" (see wsHookPath).
func WSHookMetaPath(pane proto.Pane) string { return wsHookPath(pane, ".meta.json") }

// ReadPaneRuntimeMetadata reads pane's hook-owned metadata: empty when there
// is none, or when the file does not name pane itself (its tmux server and
// id), so a copied file or a token collision is never taken as pane's.
func ReadPaneRuntimeMetadata(pane proto.Pane) map[string]any {
	path := WSHookMetaPath(pane)
	if path == "" {
		return map[string]any{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]any{}
	}
	recorded := proto.Pane{Socket: stringValue(out, "tmux_socket"), ID: stringValue(out, "pane_id")}
	if !recorded.Same(pane) {
		return map[string]any{}
	}
	return out
}

func writeMetadata(pane proto.Pane, data map[string]any) error {
	path := WSHookMetaPath(pane)
	if path == "" {
		return nil
	}
	data["tmux_socket"], data["pane_id"] = proto.CanonicalSocket(pane.Socket), pane.ID
	// A pid alone is not an identity: record when the agent started, so a
	// reader can tell a recycled pid apart (#536). The time is taken once, when
	// a pid is first written; rewriting the same pid keeps it, so a reconnect
	// that still names a since-recycled pid cannot re-stamp it as current.
	if pid := intFromAny(data["agent_pid"]); pid > 0 {
		prior := ReadPaneRuntimeMetadata(pane)
		if kept, _ := prior["agent_started"].(string); kept != "" && intFromAny(prior["agent_pid"]) == pid {
			data["agent_started"] = kept
		} else if started, ok := ProcessStartTime(pid); ok {
			data["agent_started"] = started
		} else {
			delete(data, "agent_started") // an older pid's time must not stick to this one
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cert, certOK := data["birth_certificate"].(map[string]any)
	backend, agentPID := stringValue(data, "backend"), intFromAny(data["agent_pid"])
	if certOK && backend != "" && agentPID > 0 {
		writeBirthCertificate(backend, agentPID, pane, cert)
	}
	return nil
}

func writeBirthCertificate(backend string, agentPID int, pane proto.Pane, cert map[string]any) {
	if token := proto.PaneToken(pane); token != "" {
		_ = birthcert.Write(backend, agentPID, token, cert) // best effort, as every hook write
	}
}

// ClearPaneRuntimeState removes pane's hook state (pid and metadata). It
// never touches another server's pane, nor bare-numbered legacy files.
func ClearPaneRuntimeState(pane proto.Pane) {
	if wsHookPath(pane, "") == "" {
		return
	}
	for _, suffix := range []string{".pid", ".meta.json"} {
		_ = os.Remove(wsHookPath(pane, suffix))
	}
}

func daemonConnection() (string, string) {
	if cfg, err := config.Load(); err == nil {
		return fmt.Sprintf("http://%s:%d", cfg.Daemon.Host, cfg.Daemon.Port), cfg.Daemon.AuthToken
	}
	host := firstNonempty(os.Getenv("REPOWIRE_DAEMON_HOST"), "127.0.0.1")
	port := firstNonempty(os.Getenv("REPOWIRE_DAEMON_PORT"), "8377")
	return "http://" + host + ":" + port, os.Getenv("REPOWIRE_AUTH_TOKEN")
}

func daemonRequest(method, path string, payload any, timeout time.Duration) (int, map[string]any) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil
		}
		body = bytes.NewReader(raw)
	}
	baseURL, authToken := daemonConnection()
	req, err := http.NewRequest(method, baseURL+path, body)
	if err != nil {
		return 0, nil
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	var result map[string]any
	_ = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&result)
	return resp.StatusCode, result
}

func daemonGet(path string) map[string]any {
	status, result := daemonRequest(http.MethodGet, path, nil, 2*time.Second)
	if status < 200 || status >= 300 {
		return nil
	}
	return result
}

// daemonPost posts payload and returns the daemon's JSON answer, or nil and a
// log line on anything but a 2xx.
func daemonPost(path string, payload any) map[string]any {
	status, result := daemonRequest(http.MethodPost, path, payload, 2*time.Second)
	if status < 200 || status >= 300 {
		if status == 0 {
			errf("POST %s: daemon unreachable", path)
		} else {
			errf("POST %s: daemon answered %d%s", path, status, detailOf(result))
		}
		return nil
	}
	return result
}

// detailOf is ": <detail>" from a daemon error body, or "".
func detailOf(result map[string]any) string {
	if detail := stringValue(result, "detail"); detail != "" {
		return ": " + detail
	}
	return ""
}

// updateStatus reports status and turn state; native carries the runtime's
// session name and title (nativeFields) on the same request.
func updateStatus(identifier, status, turnState, model string, byPane bool, native map[string]any) bool {
	if identifier == "" {
		return false
	}
	payload := map[string]any{"name": identifier, "status": status}
	for key, value := range native {
		payload[key] = value
	}
	if byPane {
		payload["pane_id"] = identifier
		setTmuxSocket(payload)
		delete(payload, "name")
	}
	if turnState != "" {
		payload["turn_state"] = turnState
	}
	if model != "" {
		payload["model"] = model
		source := map[string]string{"idle": "hook_stop", "working": "hook_user_prompt_submit"}[turnState]
		if source == "" {
			source = "hook_session_update"
		}
		payload["metadata"] = map[string]any{
			"model_source":      source,
			"model_observed_at": time.Now().UTC().Format(time.RFC3339Nano),
		}
	}
	return daemonPost("/session/update", payload) != nil
}

// tmuxCmd is tmux on socket's server: -S names it in the call itself, so no
// inherited or scrubbed $TMUX can send the call to another server (#1399).
// An unknown socket leaves the choice to tmux ($TMUX, else the default).
func tmuxCmd(socket string, args ...string) *exec.Cmd {
	if socket != "" {
		args = append([]string{"-S", socket}, args...)
	}
	return tmuxcmd.Command(args...)
}

// ownPane is the pane this hook runs in, on its own tmux server, or the zero
// Pane outside tmux.
func ownPane() proto.Pane {
	id := getPaneID()
	if id == "" {
		return proto.Pane{}
	}
	return proto.Pane{Socket: placeSocket(id), ID: id}
}

func getPaneID() string {
	if pane := os.Getenv("TMUX_PANE"); pane != "" {
		return pane
	}
	parents := processParents(os.Getppid())
	out, err := tmuxCmd(proto.EnvTmuxSocket(), "list-panes", "-a", "-F", "#{pane_id} #{pane_pid}").Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			pid, _ := strconv.Atoi(fields[1])
			if parents[pid] {
				return fields[0]
			}
		}
	}
	// No tmux pane is ours. Fail closed: an untargeted `tmux display-message`
	// answers for the $TMUX session's active pane, which can be another
	// peer's (#647). A rex block is named by its own environment, as
	// $TMUX_PANE names a tmux pane; tmux wins above because a tmux inside a
	// rex tab is the innermost place.
	if block := os.Getenv("REX_BLOCK"); proto.IsRexBlock(block) {
		return block
	}
	return ""
}

func processSnapshot() (map[int][]int, map[int]string, map[int]int, error) {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil, nil, nil, err
	}
	children := map[int][]int{}
	commands := map[int]string{}
	parents := map[int]int{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil {
			continue
		}
		parents[pid] = ppid
		children[ppid] = append(children[ppid], pid)
		commands[pid] = strings.ToLower(filepath.Base(strings.Join(fields[2:], " ")))
	}
	return children, commands, parents, nil
}

func processParents(start int) map[int]bool {
	_, _, parents, err := processSnapshot()
	if err != nil {
		return nil
	}
	out := map[int]bool{}
	for pid, n := start, 0; pid > 1 && n < 128; n++ {
		if out[pid] {
			break
		}
		out[pid] = true
		pid = parents[pid]
	}
	return out
}

// paneCommand is the command in the foreground of pane, by its plug; false
// when the plug could not tell.
func paneCommand(pane proto.Pane) (string, bool) {
	if proto.IsRexBlock(pane.ID) {
		b, found, err := rexcmd.Inspect(pane.Socket, pane.ID)
		return b.Command, found && err == nil
	}
	return tmuxValue(pane, "#{pane_current_command}")
}

func tmuxValue(pane proto.Pane, format string) (string, bool) {
	out, err := tmuxCmd(pane.Socket, "display-message", "-t", pane.ID, "-p", format).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", true
		}
		return "", false
	}
	value := strings.TrimSpace(string(out))
	return value, value != ""
}

// panePID returns the pane's root pid; (0, true) when the pane is gone. The
// pane echoes its own id: tmux 3.5 answers a missing target with empty formats
// and exit 0 from inside a client, which must read as gone, not inconclusive,
// or the pane's ws-hook never exits.
func panePID(pane proto.Pane) (int, bool) {
	if proto.IsRexBlock(pane.ID) {
		b, found, err := rexcmd.Inspect(pane.Socket, pane.ID)
		if !found {
			return 0, true
		}
		return b.RootPID, err == nil
	}
	out, err := tmuxCmd(pane.Socket, "display-message", "-t", pane.ID, "-p", "#{pane_id} #{pane_pid}").Output()
	if err != nil {
		var exit *exec.ExitError
		return 0, errors.As(err, &exit) // tmux answered: no server, or no such pane
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[0] != pane.ID {
		return 0, true
	}
	pid, err := strconv.Atoi(fields[1])
	return pid, err == nil
}

// paneGone reports that tmux, reached, does not have the pane. tmux 3.5
// answers a missing target with exit 0 and an empty echo; older versions say
// "can't find pane". Any failure to reach tmux at all (no server, a refused or
// would-block socket, a socket path too long) exits 1 too, but says nothing
// about the pane, so it is never "gone": unlike panePID, which counts every
// exit error as an answer and is only read behind a strike limit.
func paneGone(pane proto.Pane) bool {
	if proto.IsRexBlock(pane.ID) {
		gone, _, _ := rexcmd.Gone(pane.Socket, pane.ID)
		return gone
	}
	out, err := tmuxCmd(pane.Socket, "display-message", "-t", pane.ID, "-p", "#{pane_id}").Output()
	if err == nil {
		return strings.TrimSpace(string(out)) != pane.ID
	}
	var exit *exec.ExitError
	return errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "can't find pane")
}

func commandIsShell(pid int) (bool, bool) {
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false, false
	}
	return shellCommands[strings.TrimPrefix(strings.ToLower(filepath.Base(strings.TrimSpace(string(out)))), "-")], true
}

// ProcessStartTime returns when pid started, as ps reports it. Together with the
// pid it identifies one process; a recycled pid has a different start time.
func ProcessStartTime(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	// The hook and the daemon run with different environments; pin the format.
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	started := strings.TrimSpace(string(out))
	return started, err == nil && started != ""
}

// ProcessStartedAt is ProcessStartTime as a time. ps lstart has one-second
// resolution, so the result is at most a second earlier than the real start.
func ProcessStartedAt(pid int) (time.Time, bool) {
	started, ok := ProcessStartTime(pid)
	if !ok {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(started), " "), time.UTC)
	return at, err == nil
}

func findAgentPID(pane proto.Pane) int {
	_, pid := capturePaneBaseline(pane)
	return pid
}

func capturePaneBaseline(pane proto.Pane) (string, int) {
	root, ok := panePID(pane)
	if !ok {
		return "", 0
	}
	children, commands, _, err := processSnapshot()
	if err != nil {
		return "", 0
	}
	return paneTreeFind(root, children, commands, func(cmd string) bool { return cmd != "" && !shellCommands[cmd] })
}

// paneTreeFind returns the first process in the pane's tree, root first, whose
// command satisfies match. A gone pane has no root (tmux reports no pid) and so
// no tree: searching from pid 0 would walk every process on the machine, and an
// orphaned ws-hook would adopt launchd or another session's agent as its own.
func paneTreeFind(root int, children map[int][]int, commands map[int]string, match func(string) bool) (string, int) {
	if root <= 0 {
		return "", 0
	}
	queue := []int{root}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if cmd := strings.TrimPrefix(commands[pid], "-"); match(cmd) {
			return cmd, pid
		}
		queue = append(queue, children[pid]...)
	}
	return "", 0
}

// paneSafe returns nil when the probe itself was inconclusive.
func paneSafe(pane proto.Pane, expectedCommand string) *bool {
	root, ok := panePID(pane)
	if !ok {
		return nil
	}
	if root <= 0 {
		v := false
		return &v
	}
	children, commands, _, err := processSnapshot()
	if err != nil {
		return nil
	}
	if expectedCommand == "" {
		command, conclusive := paneCommand(pane)
		if !conclusive {
			return nil
		}
		command = strings.TrimPrefix(strings.ToLower(filepath.Base(command)), "-")
		v := command != "" && !shellCommands[command]
		return &v
	}
	_, pid := paneTreeFind(root, children, commands, func(cmd string) bool { return cmd == expectedCommand })
	v := pid > 0
	return &v
}

func findExpectedAgentPID(pane proto.Pane, expectedCommand string) int {
	if expectedCommand == "" {
		return findAgentPID(pane)
	}
	root, ok := panePID(pane)
	if !ok {
		return 0
	}
	children, commands, _, err := processSnapshot()
	if err != nil {
		return 0
	}
	_, pid := paneTreeFind(root, children, commands, func(cmd string) bool { return cmd == expectedCommand })
	return pid
}

// ConsumeSpawnHint claims the spawn hint for a runtime that came up at path
// (backend) in place. Hints for one path queue up when spawns follow each
// other, so a runtime that knows its pane takes that pane's hint, or one that
// names no pane, and leaves the others queued: never an older spawn's (#1531).
// One whose pane is not known (place.ID "") takes liveHint's.
func ConsumeSpawnHint(path, backend string, place proto.Pane) map[string]any {
	return takeSpawnHint(path, backend, hintForPlace(place))
}

// ConsumeThreadSpawnHint is ConsumeSpawnHint for a reader that knows its
// runtime session but not surely its pane (the Codex bridge). A restart's hint
// names the session it resumes, so another thread leaves it queued (#1568). A
// hint that names none (a spawn's, or a restart into a new session) is taken
// by place, as ConsumeSpawnHint does.
func ConsumeThreadSpawnHint(path, backend, sessionID string, place proto.Pane) map[string]any {
	return takeSpawnHint(path, backend, hintForSession(sessionID, hintForPlace(place)))
}

// hintForSession keeps a hint choose would take when it resumes a session
// other than sessionID.
func hintForSession(sessionID string, choose func(map[string]any) hintVerdict) func(map[string]any) hintVerdict {
	return func(hint map[string]any) hintVerdict {
		verdict := choose(hint)
		if resumes := stringValue(hint, "resume_id"); verdict == hintTake && resumes != "" && resumes != sessionID {
			return hintKeep
		}
		return verdict
	}
}

func hintForPlace(place proto.Pane) func(map[string]any) hintVerdict {
	if place.ID == "" {
		return liveHint
	}
	place = proto.PaneOf(place.Socket, place.ID)
	return func(hint map[string]any) hintVerdict {
		pane := stringValue(hint, "pane_id")
		if pane == "" {
			return hintTake
		}
		// A pane id names a pane only within one tmux server: when the hint
		// and the reader both name theirs, they must agree (#1033).
		if match, _ := proto.PaneOf(stringValue(hint, "tmux_socket"), pane).Matches(place); match {
			return hintTake
		}
		return hintKeep
	}
}

// liveHint takes a hint that names no pane, or whose pane is still there. A
// hint whose pane its own server says is gone is dropped as it is read: its
// runtime can never come up. A hint that names no server (written before
// hints did) is never judged.
func liveHint(hint map[string]any) hintVerdict {
	pane, server := stringValue(hint, "pane_id"), stringValue(hint, "tmux_socket")
	if pane != "" && server != "" && spawnHintPaneGone(proto.Pane{Socket: server, ID: pane}) {
		return hintDrop
	}
	return hintTake
}

// ConsumeFirstSpawnHint claims the oldest hint whose pane among accepts,
// judging none: first come, as every claim was before #1531. It is for a
// reader that cannot tell whether such a hint is its own, so skipping a gone
// one would only hand it a live spawn's instead (the Codex bridge, on rex
// blocks its tmux scan cannot see; #1355 would let it tell). One that resumes
// a session other than sessionID is surely not its own, and stays queued.
func ConsumeFirstSpawnHint(path, backend, sessionID string, among func(pane string) bool) map[string]any {
	return takeSpawnHint(path, backend, hintForSession(sessionID, func(hint map[string]any) hintVerdict {
		if among(stringValue(hint, "pane_id")) {
			return hintTake
		}
		return hintKeep
	}))
}

// spawnHintPaneGone is paneGone, a seam so tests need no tmux.
var spawnHintPaneGone = paneGone

// ConsumeSpawnHintFor claims the next queued spawn hint addressed to peerID
// (a restart relaunching that peer), leaving hints for other spawns queued.
func ConsumeSpawnHintFor(path, backend, peerID string) map[string]any {
	if peerID == "" {
		return nil
	}
	return takeSpawnHint(path, backend, func(hint map[string]any) hintVerdict {
		if stringValue(hint, "peer_id") == peerID {
			return hintTake
		}
		return hintKeep
	})
}

// hintVerdict is what a reader does with one queued hint.
type hintVerdict int

const (
	hintKeep hintVerdict = iota // leave it queued for another runtime
	hintTake                    // claim it
	hintDrop                    // remove it: its runtime can never come up
)

func takeSpawnHint(path, backend string, choose func(map[string]any) hintVerdict) map[string]any {
	// The daemon keys a hint by the path with its symlinks resolved
	// (service.NormPath); a runtime's working directory may name it through
	// a symlink (/tmp on macOS).
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	hash := sha256.Sum256([]byte(abs + "::" + backend))
	key := hex.EncodeToString(hash[:])[:16]
	target := cachePath("spawn-hints", key+".json")
	// Judge on a first read, outside the lock: choose may ask tmux or rex
	// whether a pane is gone, and the daemon must not wait on that to queue
	// a new spawn's hint. Then apply the verdicts under the lock to the queue
	// as it is by then; a hint queued in between is kept.
	verdicts := map[string]hintVerdict{}
	for _, item := range readSpawnHints(target) {
		if verdict := choose(item); verdict != hintKeep {
			verdicts[spawnHintKey(item)] = verdict
			if verdict == hintTake {
				break
			}
		}
	}
	if len(verdicts) == 0 {
		return nil // nothing matched: leave the queue as it was
	}
	var selected map[string]any
	fsutil.Locked(target, func() {
		var fresh []map[string]any
		changed := false
		for _, item := range readSpawnHints(target) {
			switch verdict := verdicts[spawnHintKey(item)]; {
			case verdict == hintTake && selected == nil:
				selected, changed = item, true
			case verdict == hintDrop:
				changed = true
			default:
				fresh = append(fresh, item)
			}
		}
		if !changed {
			return
		}
		if len(fresh) == 0 {
			_ = os.Remove(target)
		} else if raw, err := json.Marshal(fresh); err == nil {
			_ = fsutil.WriteFileAtomic(target, raw, 0o600)
		}
	})
	return selected
}

// readSpawnHints is the queue at target without expired or malformed hints,
// accepting the legacy single-hint format.
func readSpawnHints(target string) []map[string]any {
	raw, err := os.ReadFile(target)
	if err != nil {
		return nil
	}
	var queue []map[string]any
	if json.Unmarshal(raw, &queue) != nil {
		var one map[string]any
		if json.Unmarshal(raw, &one) == nil {
			queue = []map[string]any{one}
		}
	}
	var valid []map[string]any
	now := time.Now()
	for _, item := range queue {
		ts, ok := item["ts"].(float64)
		circle, isString := item["circle"].(string)
		if ok && isString && circle != "" && now.Sub(time.Unix(int64(ts), 0)) <= hintTTL {
			valid = append(valid, item)
		}
	}
	return valid
}

// spawnHintKey names one queued hint across two reads of the queue.
func spawnHintKey(hint map[string]any) string {
	ts, _ := hint["ts"].(float64)
	return fmt.Sprintf("%s\x00%s\x00%v", stringValue(hint, "pane_id"), stringValue(hint, "peer_id"), ts)
}

// markOffline retires peerID terminally on behalf of the execution in paneID
// (agentPID when known); the daemon ignores it if a restart replaced that
// execution.
// markOffline reports peerID offline. epoch is the reporting ws-hook's: the
// daemon ignores the report from a hook a newer one replaced (#1399). Other
// reporters (SessionEnd, a takeover) pass "".
func markOffline(peerID, reason, source, detail, paneID string, agentPID int, epoch string) {
	if peerID == "" {
		return
	}
	body := map[string]any{"reason": reason, "source": source, "detail": detail, "terminal": true, "pane_id": paneID}
	if agentPID > 0 {
		body["agent_pid"] = agentPID
	}
	if epoch != "" {
		body["hook_epoch"] = epoch
	}
	daemonPost("/peers/"+url.PathEscape(peerID)+"/offline", body)
}

func stringValue(m map[string]any, key string) string {
	value, _ := m[key].(string)
	return value
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// intValue reads a JSON number (decoded as float64) or int.
func intValue(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func boolValue(m map[string]any, key string) bool {
	value, _ := m[key].(bool)
	return value
}

func getDisplayName() string {
	if value := os.Getenv("REPOWIRE_DISPLAY_NAME"); value != "" {
		return value
	}
	cwd, _ := os.Getwd()
	return filepath.Base(cwd)
}

func parentPID(pid int) int {
	_, _, parents, err := processSnapshot()
	if err != nil {
		return 0
	}
	return parents[pid]
}

func gitOutput(cwd string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func compactJSON(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func errf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "repowire: "+format+"\n", args...)
}

func randomHex(n int) string {
	buf := make([]byte, (n+1)/2)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)[:n]
	}
	return hex.EncodeToString(buf)[:n]
}

// setTmuxSocket adds the server of the pane a body names (its pane_id) to
// it: a pane id is unique only within one server (#1033). The key keeps its
// name for a rex block, whose server is its rex server (placeSocket).
func setTmuxSocket(body map[string]any) {
	id, _ := body["pane_id"].(string)
	if socket := placeSocket(id); socket != "" {
		body["tmux_socket"] = socket
	}
}

// placeSocket is the server of place id as this hook sees it: for a rex
// block, $REX_SERVER (the hook runs in that block, or under its agent);
// otherwise the tmux server this hook's pane lives on (tmuxSocket).
func placeSocket(id string) string {
	if proto.IsRexBlock(id) {
		return os.Getenv("REX_SERVER")
	}
	return tmuxSocket()
}

// knownTmuxSocket keeps tmuxSocket's answer once tmux gave one.
var knownTmuxSocket struct {
	sync.Mutex
	pane, socket string
}

// tmuxSocket is the tmux server this hook's pane lives on: $TMUX's, or, for
// a hook started outside tmux (rehook spawns it from the daemon, whose
// environment has no $TMUX), the server tmux finds the pane on, asked of the
// pane itself (#1231). "" when neither tells.
func tmuxSocket() string {
	if socket := proto.EnvTmuxSocket(); socket != "" {
		return socket
	}
	pane := getPaneID()
	if pane == "" {
		return ""
	}
	if proto.IsRexBlock(pane) {
		return "" // a rex block is on no tmux server (placeSocket)
	}
	knownTmuxSocket.Lock()
	defer knownTmuxSocket.Unlock()
	if knownTmuxSocket.pane == pane && knownTmuxSocket.socket != "" {
		return knownTmuxSocket.socket
	}
	// tmux renders the format even for a pane it does not have (with an
	// empty pane id), so the answer counts only when it names this pane.
	out, _ := tmuxValue(proto.Pane{ID: pane}, "#{pane_id}|#{socket_path}") // which server: tmux's own answer
	id, path, _ := strings.Cut(out, "|")
	socket := ""
	if id == pane {
		socket = proto.CanonicalSocket(path)
	}
	knownTmuxSocket.pane, knownTmuxSocket.socket = pane, socket
	return socket
}

// paneQuery is the query naming pane in this hook's tmux server.
func paneQuery(pane string) url.Values {
	q := url.Values{"pane_id": {pane}}
	if socket := placeSocket(pane); socket != "" {
		q.Set("tmux_socket", socket)
	}
	return q
}

// CodexThreadPeerID is the mesh peer the bridge recorded for Codex thread
// threadID ("" for none, or for a thread closed on the mesh). A shell a
// Codex App Server thread runs has no pane of its own, only
// CODEX_THREAD_ID, so this is how the CLI there knows whose it is.
func CodexThreadPeerID(threadID string) string {
	identity := ReadRuntimeIdentity("codex", threadID)
	if closed, _ := identity["mesh_closed"].(bool); closed {
		return ""
	}
	cert, _ := identity["birth_certificate"].(map[string]any)
	return stringValue(cert, "peer_id")
}
