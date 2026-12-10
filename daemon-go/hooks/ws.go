package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

const (
	claudeMessagingSocketEnv = "CLAUDE_CODE_MESSAGING_SOCKET"
	claudeMessagingTokenEnv  = "CLAUDE_CODE_MESSAGING_TOKEN"
)

func startWSHook(paneID, peerID, displayName, backend, cwd string, agentPID int, lock *os.File) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(wsHookPath(paneID, ".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	env := append(os.Environ(),
		"REPOWIRE_DISPLAY_NAME="+displayName,
		"REPOWIRE_PEER_ID="+peerID,
		"REPOWIRE_AGENT_PID="+strconv.Itoa(agentPID),
		"REPOWIRE_BACKEND="+backend,
		"REPOWIRE_HOOK_LOCK_FD=3",
		"TMUX_PANE="+paneID,
	)
	meta := ReadPaneRuntimeMetadata(paneID)
	if socket := stringValue(meta, "claude_messaging_socket"); socket != "" {
		env = append(env, claudeMessagingSocketEnv+"="+socket)
	}
	if token := stringValue(meta, "claude_messaging_token"); token != "" {
		env = append(env, claudeMessagingTokenEnv+"="+token)
	}
	cmd := exec.Command(executable, "ws-hook")
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	path := wsHookPath(paneID, ".pid")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	return os.Rename(tmp, path)
}

func killPIDFile(path string, signal syscall.Signal) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err == nil && pid > 0 {
		_ = syscall.Kill(pid, signal)
	}
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errorsIsPermission(err)
}

func errorsIsPermission(err error) bool {
	return err == syscall.EPERM
}

func maybeRespawn(paneID, backend, cwd string) bool {
	if paneID == "" {
		return false
	}
	raw, err := os.ReadFile(wsHookPath(paneID, ".pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pidAlive(pid) {
		return false
	}
	lock, err := os.OpenFile(wsHookPath(paneID, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false
	}
	meta := ReadPaneRuntimeMetadata(paneID)
	metaCWD := stringValue(meta, "cwd")
	metaBackend := firstNonempty(stringValue(meta, "backend"), "claude-code")
	displayName := stringValue(meta, "display_name")
	if metaCWD == "" || displayName == "" || backend == "" || cwd == "" || metaCWD != cwd || metaBackend != backend {
		return false
	}
	agentPID := intFromAny(meta["agent_pid"])
	return startWSHook(paneID, stringValue(meta, "peer_id"), displayName, metaBackend, metaCWD, agentPID, lock) == nil
}

// ReplaceWSHook replaces a live, healthy pane hook that runs an older binary
// (#703). Unlike a repair, it stops the running hook only when that hook's
// own metadata names this peer: the daemon proved the pane, and a hook it
// cannot place as this peer's is left running.
func ReplaceWSHook(paneID, peerID, displayName, backend, cwd string, agentPID int) (bool, error) {
	if owner := stringValue(ReadPaneRuntimeMetadata(paneID), "peer_id"); owner != peerID {
		return false, fmt.Errorf("the pane's running hook is recorded for peer %q, not %s; it was left running", owner, peerID)
	}
	return ReconcileWSHook(paneID, peerID, displayName, backend, cwd, agentPID)
}

// ReconcileWSHook replaces a disconnected pane hook after the daemon has
// independently proven pane ownership. It is the apply half of peer rehook.
func ReconcileWSHook(paneID, peerID, displayName, backend, cwd string, agentPID int) (bool, error) {
	if paneID == "" || peerID == "" || cwd == "" {
		return false, fmt.Errorf("incomplete hook identity")
	}
	lock, err := os.OpenFile(wsHookPath(paneID, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		killPIDFile(wsHookPath(paneID, ".pid"), syscall.SIGTERM)
		acquired := false
		for i := 0; i < 20; i++ {
			if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
				acquired = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !acquired {
			return false, fmt.Errorf("ws-hook lock remained contested")
		}
	}
	meta := ReadPaneRuntimeMetadata(paneID)
	delete(meta, "birth_certificate")
	meta["backend"], meta["cwd"], meta["display_name"], meta["peer_id"], meta["agent_pid"] = backend, cwd, displayName, peerID, agentPID
	if err := writeMetadata(paneID, meta); err != nil {
		return false, err
	}
	if err := startWSHook(paneID, peerID, displayName, backend, cwd, agentPID, lock); err != nil {
		return false, err
	}
	return true, nil
}

func intFromAny(value any) int {
	switch value := value.(type) {
	case float64:
		return int(value)
	case int:
		return value
	case string:
		n, _ := strconv.Atoi(value)
		return n
	default:
		return 0
	}
}

// wsConnectFrame is the ws-hook's connect frame before its tmux and
// identity details: it names the hook's protocol version and its binary's
// build, which rehook compares with the daemon's (#703).
func wsConnectFrame(displayName, circle, backend, cwd, paneID, source string) map[string]any {
	connect := map[string]any{
		"type": "connect", "display_name": displayName, "circle": circle,
		"backend": backend, "path": cwd, "pane_id": paneID, "circle_source": source,
		"hook_version": hookVersion, "capabilities": transportCapabilities(backend),
	}
	if Build != "" {
		connect["hook_build"] = Build
	}
	return connect
}

// Build is the release this binary was built as (cli.Version), set by main
// before a hook runs; the ws-hook reports it on connect.
var Build string

func RunWS() int {
	if fd, err := strconv.Atoi(os.Getenv("REPOWIRE_HOOK_LOCK_FD")); err == nil && fd >= 0 {
		syscall.CloseOnExec(fd)
	}
	paneID := os.Getenv("TMUX_PANE")
	if paneID == "" {
		errf("ws-hook: TMUX_PANE not set")
		return 1
	}
	info := getTmuxInfo()
	boundary, circle, source, err := tmuxPlacement(info)
	if err != nil {
		errf("ws-hook: load circle boundary: %v", err)
		return 1
	}
	if circle == "" {
		errf("ws-hook: no tmux circle; spawn the peer with --circle")
		return 1
	}
	displayName := getDisplayName()
	backend := firstNonempty(os.Getenv("REPOWIRE_BACKEND"), "claude-code")
	// Two pids (#542). sessionPID is the agent SessionStart registered; the
	// hook reports it while it lives, so the daemon sees one pid per agent.
	// agentPID is the pid watched for exit: the pane's first non-shell
	// process, which under a wrapper (op run, time) is the wrapper.
	sessionPID, _ := strconv.Atoi(os.Getenv("REPOWIRE_AGENT_PID"))
	session := agentProcess{pid: sessionPID}
	if started, ok := ProcessStartTime(sessionPID); ok {
		session.started = started
	}
	agentPID := sessionPID
	cwd, _ := os.Getwd()
	peerID := os.Getenv("REPOWIRE_PEER_ID")
	lastPeerID := peerID
	expectedCommand, replacementPID := capturePaneBaseline(paneID)
	if replacementPID > 0 {
		agentPID = replacementPID
	}
	if expectedCommand == "" {
		if command, ok := tmuxValue(paneID, "#{pane_current_command}"); ok {
			command = strings.TrimPrefix(strings.ToLower(command), "-")
			if !shellCommands[command] {
				expectedCommand = command
			}
		}
	}
	unsafeStrikes, failures, goneStrikes := 0, 0, 0
	for {
		// A gone pane ends the hook whatever is known of its agent (#553):
		// with an unknown (0) or recycled live agent pid, the check below
		// never fires, and a daemon that cannot be reached kept the hook
		// retrying forever. Only tmux reached and the pane absent counts, on
		// two retries in a row: a terminal offline retires the peer, and
		// every hook reconnects at once after a daemon restart.
		var gone bool
		if goneStrikes, gone = nextGoneStrikes(goneStrikes, paneGone(paneID)); gone {
			markOffline(lastPeerID, "pane_gone", "ws_hook", fmt.Sprintf("pane %s is gone", paneID), paneID, agentPID)
			ClearPaneRuntimeState(paneID)
			return 0
		}
		if agentPID > 0 && !pidAlive(agentPID) {
			if replacement := findExpectedAgentPID(paneID, expectedCommand); replacement > 0 && replacement != agentPID {
				agentPID = replacement
			} else if safe := paneSafe(paneID, expectedCommand); safe != nil && !*safe {
				markOffline(lastPeerID, "agent_exited", "ws_hook", fmt.Sprintf("agent pid %d for pane %s exited", agentPID, paneID), paneID, agentPID)
				ClearPaneRuntimeState(paneID)
				return 0
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		baseURL, authToken := daemonConnection()
		wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/ws"
		conn, _, err := websocket.Dial(ctx, wsURL, nil)
		if err != nil {
			cancel()
			failures++
			time.Sleep(backoff(failures))
			continue
		}
		conn.SetReadLimit(proto.FrameReadLimit)
		connect := wsConnectFrame(displayName, circle, backend, cwd, paneID, source)
		if target := tmuxSession(info); target != "" {
			connect["tmux_session"] = target
		}
		if paneID != "" {
			setTmuxSocket(connect)
		}
		if peerID != "" {
			connect["peer_id"] = peerID
		}
		if pid := reportedPID(session, agentPID); pid > 0 {
			connect["agent_pid"] = pid
		}
		if model := os.Getenv("REPOWIRE_MODEL"); model != "" {
			connect["model"] = model
		}
		if authToken != "" {
			connect["auth_token"] = authToken
		}
		if err := wsjson.Write(ctx, conn, connect); err != nil {
			_ = conn.CloseNow()
			cancel()
			failures++
			time.Sleep(backoff(failures))
			continue
		}
		var response map[string]any
		if err := wsjson.Read(ctx, conn, &response); err != nil {
			_ = conn.CloseNow()
			cancel()
			failures++
			time.Sleep(backoff(failures))
			continue
		}
		if stringValue(response, "type") == "error" && stringValue(response, "code") == "peer_retired" {
			_ = conn.Close(websocket.StatusNormalClosure, "retired")
			cancel()
			ClearPaneRuntimeState(paneID)
			return 0
		}
		// The daemon refused this hook's claim on the pane (#1200): its agent is
		// not running there, or another hook holds the peer's socket. Stop, and
		// say why in the hook log; the daemon marks the peer offline with the
		// same reason when no live hook holds it.
		if code := refusedHookCode(response); code != "" {
			fmt.Fprintf(os.Stderr, "ws-hook: pane %s: the daemon refused this hook (%s): %s; exiting\n", paneID, code, stringValue(response, "error"))
			_ = conn.Close(websocket.StatusNormalClosure, code)
			cancel()
			return 0
		}
		if stringValue(response, "type") != "connected" {
			_ = conn.CloseNow()
			cancel()
			failures++
			time.Sleep(backoff(failures))
			continue
		}
		failures = 0
		lastPeerID = stringValue(response, "session_id")
		peerID, displayName = confirmedIdentity(peerID, displayName, response)
		meta := ReadPaneRuntimeMetadata(paneID)
		meta["backend"], meta["cwd"], meta["display_name"], meta["peer_id"] = backend, cwd, firstNonempty(stringValue(response, "display_name"), displayName), lastPeerID
		if pid := reportedPID(session, agentPID); pid > 0 {
			meta["agent_pid"] = pid
		}
		_ = writeMetadata(paneID, meta)

		exited := make(chan bool, 1)
		if agentPID > 0 {
			go watchAgent(ctx, conn, paneID, agentPID, expectedCommand, exited)
		}
		stop := false
		for !stop {
			var message map[string]any
			if err := wsjson.Read(ctx, conn, &message); err != nil {
				select {
				case gone := <-exited:
					if gone {
						markOffline(lastPeerID, "agent_exited", "ws_hook", fmt.Sprintf("agent pid %d for pane %s exited", agentPID, paneID), paneID, agentPID)
						ClearPaneRuntimeState(paneID)
						_ = conn.CloseNow()
						cancel()
						return 0
					}
				default:
				}
				break
			}
			stop, unsafeStrikes = handleMessage(ctx, conn, message, paneID, expectedCommand, boundary, unsafeStrikes)
		}
		_ = conn.CloseNow()
		cancel()
		if stop {
			ClearPaneRuntimeState(paneID)
			return 0
		}
		time.Sleep(2 * time.Second)
	}
}

// agentProcess is a pid and the start time it had when the hook began, so a
// recycled pid is not mistaken for it (hooks live for weeks).
type agentProcess struct {
	pid     int
	started string
}

// running reports whether a is still the process the hook started with.
func (a agentProcess) running() bool {
	if a.pid <= 0 || !pidAlive(a.pid) {
		return false
	}
	if a.started == "" {
		return true
	}
	now, ok := ProcessStartTime(a.pid)
	return ok && now == a.started
}

// reportedPID is the agent pid the hook tells the daemon: the one SessionStart
// registered while that same process runs, else the watched one. Reporting a
// wrapper's pid made the daemon refuse the hook's claim as a twin, since
// SessionStart had registered the agent itself, which is also alive.
func reportedPID(session agentProcess, watched int) int {
	if session.running() {
		return session.pid
	}
	return watched
}

func watchAgent(ctx context.Context, conn *websocket.Conn, paneID string, agentPID int, expectedCommand string, exited chan<- bool) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	watched := agentPID
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if pidAlive(watched) {
				continue
			}
			if replacement := findExpectedAgentPID(paneID, expectedCommand); replacement > 0 && replacement != watched {
				watched = replacement
				continue
			}
			if safe := paneSafe(paneID, expectedCommand); safe != nil && !*safe {
				select {
				case exited <- true:
				default:
				}
				_ = conn.Close(websocket.StatusNormalClosure, "agent exited")
				return
			}
		}
	}
}

func handleMessage(ctx context.Context, conn *websocket.Conn, data map[string]any, paneID, expectedCommand string, boundary proto.CircleBoundary, unsafeStrikes int) (bool, int) {
	typ := stringValue(data, "type")
	if typ == "ping" {
		safe := paneSafe(paneID, expectedCommand)
		info := getTmuxInfo()
		pong := map[string]any{"type": "pong", "circle": proto.TmuxCircle(boundary, info.SessionName, info.WindowID)}
		if safe != nil {
			pong["pane_alive"] = *safe
		}
		_ = wsjson.Write(ctx, conn, pong)
		if safe == nil {
			return false, unsafeStrikes
		}
		if *safe {
			return false, 0
		}
		unsafeStrikes++
		return unsafeStrikes >= paneUnsafeStrikeLimit, unsafeStrikes
	}
	if typ != "ask" && typ != "notify" && typ != "broadcast" {
		return false, unsafeStrikes
	}
	from, to, text := firstNonempty(stringValue(data, "from_peer"), "unknown"), stringValue(data, "to_peer"), stringValue(data, "text")+formatAttachments(data["attachments"])
	injected := formatInboundMessage(from, stringValue(data, "from_role"), to, typ, stringValue(data, "correlation_id"), stringValue(data, "message_id"), text) + proto.RecallBlock(stringValue(data, "recall"))
	backend := firstNonempty(os.Getenv("REPOWIRE_BACKEND"), "claude-code")
	detail := "native runtime inbox unavailable"
	if backend == "claude-code" {
		socket := claudeMessagingSocket()
		if socket == "" {
			detail = "Claude native inbox unavailable; Claude Code 2.1.224 or newer is required"
		} else if err := injectClaudeInbox(socket, injected); err == nil {
			sendDeliveryAck(ctx, conn, data, "accepted", "claude inbox socket")
			return false, unsafeStrikes
		} else {
			detail = "Claude native inbox delivery failed: " + err.Error()
			errf("ws-hook: %s", detail)
		}
	} else {
		detail = "runtime " + backend + " has no native inbox transport"
	}
	sendDeliveryAck(ctx, conn, data, "failed", detail)
	if typ == "ask" {
		sendFrameError(ctx, conn, stringValue(data, "correlation_id"), detail)
	}
	return false, unsafeStrikes
}

func claudeMessagingSocket() string {
	return strings.TrimPrefix(os.Getenv(claudeMessagingSocketEnv), "uds:")
}

// stopDrainsQueue is the Stop hook's half of service.RefusesFrames (daemon side): the session
// whose ws-hook refuses frames takes its queued mail here.
func stopDrainsQueue(backend string) bool {
	return !contains(transportCapabilities(backend), proto.CapRuntimeInbox)
}

func transportCapabilities(backend string) []string {
	capabilities := []string{proto.CapDeliveryReceipts}
	if backend == "claude-code" && claudeMessagingSocket() != "" {
		capabilities = append(capabilities, proto.CapRuntimeInbox)
	}
	return capabilities
}

func injectClaudeInbox(socket, text string) error {
	conn, err := net.DialTimeout("unix", strings.TrimPrefix(socket, "uds:"), 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	encoder := json.NewEncoder(conn)
	if token := os.Getenv(claudeMessagingTokenEnv); token != "" {
		if err := encoder.Encode(map[string]any{"type": "auth", "token": token}); err != nil {
			return err
		}
	}
	return encoder.Encode(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": text},
	})
}

func formatInboundMessage(from, fromRole, to, typ, correlationID, messageID, text string) string {
	return proto.FormatInbound(from, fromRole, to, typ, correlationID, messageID, text)
}

// FormatInboundMessage preserves the human/peer trust boundary for transports
// that deliver without terminal injection, and for a message body fetched by
// id. fromRole is the frame's from_role ("human" when the daemon's human peer
// sent it, whatever that peer is named); messageID is the frame's message_id.
func FormatInboundMessage(from, fromRole, to, typ, correlationID, messageID, text string) string {
	return formatInboundMessage(from, fromRole, to, typ, correlationID, messageID, text)
}

func sendDeliveryAck(ctx context.Context, conn *websocket.Conn, data map[string]any, status, detail string) {
	typ, deliveryID := stringValue(data, "type"), stringValue(data, "delivery_id")
	if (typ != "ask" && typ != "notify") || deliveryID == "" {
		return
	}
	frame := map[string]any{"type": "delivery_ack", "delivery_id": deliveryID, "message_type": typ, "status": status}
	if detail != "" {
		frame["detail"] = detail
	}
	_ = wsjson.Write(ctx, conn, frame)
}

func sendFrameError(ctx context.Context, conn *websocket.Conn, cid, detail string) {
	_ = wsjson.Write(ctx, conn, map[string]any{"type": "error", "correlation_id": cid, "error": detail})
}

func formatAttachments(value any) string { return proto.FormatAttachments(value) }

// FormatAttachments renders delivery attachment provenance for transports that
// may additionally pass supported files through their native input API.
func FormatAttachments(value any) string { return formatAttachments(value) }

// goneStrikeLimit is how many consecutive "pane gone" answers end a hook.
const goneStrikeLimit = 2

// nextGoneStrikes counts consecutive gone answers; any other answer resets
// the count, so a single bad probe never adds up across a long run.
func nextGoneStrikes(prev int, gone bool) (int, bool) {
	if !gone {
		return 0, false
	}
	return prev + 1, prev+1 >= goneStrikeLimit
}

// refusedHookCode is the daemon's refusal of this hook's pane claim (#1200),
// or "": its agent is not running in the pane, or it reports no agent pid
// while another hook holds the peer's socket. The hook stops on either.
func refusedHookCode(response map[string]any) string {
	if stringValue(response, "type") != "error" {
		return ""
	}
	switch code := stringValue(response, "code"); code {
	case "agent_not_in_pane", "unproven_takeover":
		return code
	}
	return ""
}

func backoff(failures int) time.Duration {
	seconds := 1
	for i := 1; i < failures && seconds < 30; i++ {
		seconds *= 2
	}
	if seconds > 30 {
		seconds = 30
	}
	return time.Duration(seconds) * time.Second
}

// confirmedIdentity is what the next reconnect claims after a connected frame:
// the identity the daemon confirmed, not the one the hook was started with. A
// long-lived hook outlives daemon restarts and identity changes, and resending
// its start-time claim left the daemon to guess after each restart. A wrong
// confirmation is therefore sticky too: the daemon is the authority, and
// recovery is a native session rename or an agent restart.
func confirmedIdentity(peerID, displayName string, connected map[string]any) (string, string) {
	if id := stringValue(connected, "session_id"); id != "" {
		peerID = id
	}
	if name := stringValue(connected, "display_name"); name != "" {
		displayName = name
	}
	return peerID, displayName
}
