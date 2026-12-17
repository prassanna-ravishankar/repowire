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

// startWSHook starts pane's ws-hook for peerID. epoch is the one the hook
// presents on connect: a fresh one hands it the peer's socket (#1399). lock
// is the pane's hook lock, held, when the caller took it; without it (an
// older hook still holds it) the new hook takes it once connected, as the
// daemon's handover retires the older one.
// placeEnv is what a ws-hook started for pane needs to find its server. The
// hook's own tmux calls name pane's server with -S; $TMUX is set for whatever
// reads it instead (a hook started by the daemon has none). A rex block's
// hook gets its block and server the way rex sets them in the block, so a
// hook rehook starts from the daemon reads them too.
func placeEnv(pane proto.Pane) []string {
	if proto.IsRexBlock(pane.ID) {
		return []string{"REX_BLOCK=" + pane.ID, "REX_SERVER=" + pane.Socket}
	}
	if proto.EnvTmuxSocket() != proto.CanonicalSocket(pane.Socket) {
		return []string{"TMUX=" + pane.Socket + ",0,0"}
	}
	return nil
}

func startWSHook(pane proto.Pane, peerID, displayName, backend, cwd string, agentPID int, epoch string, lock *os.File) error {
	if wsHookPath(pane, "") == "" {
		return fmt.Errorf("pane %q has no known tmux server; a ws-hook needs one (#1399)", pane.ID)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(wsHookPath(pane, ".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	env := append(os.Environ(),
		"REPOWIRE_DISPLAY_NAME="+displayName,
		"REPOWIRE_PEER_ID="+peerID,
		"REPOWIRE_AGENT_PID="+strconv.Itoa(agentPID),
		"REPOWIRE_BACKEND="+backend,
		"REPOWIRE_HOOK_EPOCH="+epoch,
		"TMUX_PANE="+pane.ID,
	)
	if lock != nil {
		env = append(env, "REPOWIRE_HOOK_LOCK_FD=3")
	}
	env = append(env, placeEnv(pane)...)
	meta := ReadPaneRuntimeMetadata(pane)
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
	if lock != nil {
		cmd.ExtraFiles = []*os.File{lock}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := writeHookPID(pane, cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	return nil
}

// writeHookPID records pane's ws-hook as "<pid> <start time> <socket>": the
// pid alone is no identity once the process is gone and the pid reused (#1399).
func writeHookPID(pane proto.Pane, pid int) error {
	started, ok := ProcessStartTime(pid)
	if !ok {
		return fmt.Errorf("ws-hook pid %d has no start time", pid)
	}
	path := wsHookPath(pane, ".pid")
	tmp := path + ".tmp"
	line := strconv.Itoa(pid) + "\t" + started + "\t" + proto.CanonicalSocket(pane.Socket) + "\n"
	if err := os.WriteFile(tmp, []byte(line), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// liveHookPID is pane's recorded ws-hook, when that very process still runs:
// the record names pane's own server, the pid's start time is the recorded
// one, and the process is a ws-hook. A record in any other form (a bare pid,
// from before #1399) proves nothing.
func liveHookPID(pane proto.Pane) (int, bool) {
	raw, err := os.ReadFile(wsHookPath(pane, ".pid"))
	if err != nil {
		return 0, false
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\t")
	if len(fields) != 3 || fields[2] != proto.CanonicalSocket(pane.Socket) || fields[2] == "" {
		return 0, false
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 || !pidAlive(pid) {
		return 0, false
	}
	if started, ok := ProcessStartTime(pid); !ok || started != fields[1] {
		return 0, false
	}
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil || !strings.Contains(string(out), " ws-hook") {
		return 0, false
	}
	return pid, true
}

// signalHook signals pane's ws-hook, only when liveHookPID proves it: a
// process is never signalled on the strength of a pane key alone (#1399).
func signalHook(pane proto.Pane, signal syscall.Signal) bool {
	pid, ok := liveHookPID(pane)
	return ok && syscall.Kill(pid, signal) == nil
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

func maybeRespawn(pane proto.Pane, backend, cwd string) bool {
	// Only a pane whose hook was recorded and is no longer running: no record
	// means no hook was ever started here, and a running one needs nothing.
	if _, err := os.Stat(wsHookPath(pane, ".pid")); wsHookPath(pane, "") == "" || err != nil {
		return false
	}
	if _, running := liveHookPID(pane); running {
		return false
	}
	lock, err := os.OpenFile(wsHookPath(pane, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false
	}
	meta := ReadPaneRuntimeMetadata(pane)
	metaCWD := stringValue(meta, "cwd")
	metaBackend := firstNonempty(stringValue(meta, "backend"), "claude-code")
	displayName := stringValue(meta, "display_name")
	if metaCWD == "" || displayName == "" || backend == "" || cwd == "" || metaCWD != cwd || metaBackend != backend {
		return false
	}
	agentPID := intFromAny(meta["agent_pid"])
	// The dead hook's epoch: the daemon still has it as the peer's current one.
	return startHook(pane, stringValue(meta, "peer_id"), displayName, metaBackend, metaCWD, agentPID, stringValue(meta, "hook_epoch"), lock) == nil
}

// ReplaceWSHook replaces a live, healthy pane hook that runs an older binary
// (#703). Unlike a repair, it stops the running hook only when that hook's
// own metadata names this peer: the daemon proved the pane, and a hook it
// cannot place as this peer's is left running.
func ReplaceWSHook(pane proto.Pane, peerID, displayName, backend, cwd string, agentPID int, epoch string) (bool, error) {
	if owner := stringValue(ReadPaneRuntimeMetadata(pane), "peer_id"); owner != peerID {
		return false, fmt.Errorf("the pane's running hook is recorded for peer %q, not %s; it was left running", owner, peerID)
	}
	return ReconcileWSHook(pane, peerID, displayName, backend, cwd, agentPID, epoch)
}

// ReconcileWSHook replaces a disconnected pane hook after the daemon has
// independently proven pane ownership. It is the apply half of peer rehook.
// With an epoch from the daemon, a hook still holding the pane is left to
// the handover: the new hook presents the epoch and the daemon retires the
// old one (#1399). Without one, the old hook is signalled, and only when its
// pid record proves it.
func ReconcileWSHook(pane proto.Pane, peerID, displayName, backend, cwd string, agentPID int, epoch string) (bool, error) {
	if wsHookPath(pane, "") == "" || peerID == "" || cwd == "" {
		return false, fmt.Errorf("incomplete hook identity (a pane needs a known tmux server, #1399)")
	}
	lock, err := os.OpenFile(wsHookPath(pane, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	held := lock
	switch {
	case syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil:
	case epoch != "":
		held = nil // the handover retires the hook holding it
	default:
		signalHook(pane, syscall.SIGTERM)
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
	meta := ReadPaneRuntimeMetadata(pane)
	delete(meta, "birth_certificate")
	meta["backend"], meta["cwd"], meta["display_name"], meta["peer_id"], meta["agent_pid"] = backend, cwd, displayName, peerID, agentPID
	if epoch != "" {
		meta["hook_epoch"] = epoch
	}
	if err := writeMetadata(pane, meta); err != nil {
		return false, err
	}
	if err := startHook(pane, peerID, displayName, backend, cwd, agentPID, epoch, held); err != nil {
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
// sessionAgentPIDKey names, in pane metadata, the process SessionStart
// registered hook_session_id for.
const sessionAgentPIDKey = "session_agent_pid"

// agentRuntimeSession is the runtime session SessionStart registered for
// the agent pid in pane, from the pane's metadata while it is still that
// agent's, else "" (#1550). It matches the process SessionStart recorded,
// never agent_pid, which a reconnect rewrites.
func agentRuntimeSession(pane proto.Pane, pid int) string {
	meta := ReadPaneRuntimeMetadata(pane)
	if pid <= 0 || intFromAny(meta[sessionAgentPIDKey]) != pid {
		return ""
	}
	return stringValue(meta, "hook_session_id")
}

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
	info := detectPlacement()
	pane := info.Pane
	// The hook's epoch (#1399): presented on every connect, replaced by the
	// one the daemon confirms. Without an inherited lock, the hook takes the
	// pane's lock once connected (its predecessor exits on the handover).
	epoch := os.Getenv("REPOWIRE_HOOK_EPOCH")
	lockHeld := os.Getenv("REPOWIRE_HOOK_LOCK_FD") != ""
	if wsHookPath(pane, "") == "" {
		errf("ws-hook: pane %s has no known tmux server; its state cannot be kept apart from other servers' panes (#1399)", paneID)
		return 1
	}
	boundary, circle, source, err := placementCircle(info)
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
	expectedCommand, replacementPID := capturePaneBaseline(pane)
	if replacementPID > 0 {
		agentPID = replacementPID
	}
	if expectedCommand == "" {
		if command, ok := paneCommand(pane); ok {
			command = strings.TrimPrefix(strings.ToLower(command), "-")
			if !shellCommands[command] {
				expectedCommand = command
			}
		}
	}
	unsafeStrikes, failures, goneStrikes := 0, 0, 0
	// ledger outlives each connection, so a repeat sent on a replacement
	// socket or in a later replay is acked, not injected again (#1366).
	ledger := NewDeliveryLedger()
	for {
		// A gone pane ends the hook whatever is known of its agent (#553):
		// with an unknown (0) or recycled live agent pid, the check below
		// never fires, and a daemon that cannot be reached kept the hook
		// retrying forever. Only tmux reached and the pane absent counts, on
		// two retries in a row: a terminal offline retires the peer, and
		// every hook reconnects at once after a daemon restart.
		var gone bool
		if goneStrikes, gone = nextGoneStrikes(goneStrikes, paneGone(pane)); gone {
			markOffline(lastPeerID, "pane_gone", "ws_hook", fmt.Sprintf("pane %s is gone", paneID), paneID, agentPID, epoch)
			clearOwnPaneState(pane, epoch)
			return 0
		}
		if agentPID > 0 && !pidAlive(agentPID) {
			if replacement := findExpectedAgentPID(pane, expectedCommand); replacement > 0 && replacement != agentPID {
				agentPID = replacement
			} else if safe := paneSafe(pane, expectedCommand); safe != nil && !*safe {
				markOffline(lastPeerID, "agent_exited", "ws_hook", fmt.Sprintf("agent pid %d for pane %s exited", agentPID, paneID), paneID, agentPID, epoch)
				clearOwnPaneState(pane, epoch)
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
		connect["hook_epoch"] = epoch
		if target := info.Label; target != "" {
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
			if s := agentRuntimeSession(pane, pid); s != "" {
				connect["runtime_session"] = s
			}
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
			clearOwnPaneState(pane, epoch)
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
		epoch = firstNonempty(stringValue(response, "hook_epoch"), epoch)
		if !lockHeld {
			lockHeld = true
			go holdPaneLock(pane)
		}
		meta := ReadPaneRuntimeMetadata(pane)
		meta["backend"], meta["cwd"], meta["display_name"], meta["peer_id"] = backend, cwd, firstNonempty(stringValue(response, "display_name"), displayName), lastPeerID
		if epoch != "" {
			meta["hook_epoch"] = epoch
		}
		if pid := reportedPID(session, agentPID); pid > 0 {
			meta["agent_pid"] = pid
		}
		_ = writeMetadata(pane, meta)

		exited := make(chan bool, 1)
		if agentPID > 0 {
			go watchAgent(ctx, conn, pane, agentPID, expectedCommand, exited)
		}
		stop := false
		for !stop {
			var message map[string]any
			if err := wsjson.Read(ctx, conn, &message); err != nil {
				select {
				case gone := <-exited:
					if gone {
						markOffline(lastPeerID, "agent_exited", "ws_hook", fmt.Sprintf("agent pid %d for pane %s exited", agentPID, paneID), paneID, agentPID, epoch)
						clearOwnPaneState(pane, epoch)
						_ = conn.CloseNow()
						cancel()
						return 0
					}
				default:
				}
				break
			}
			stop, unsafeStrikes = handleMessage(ctx, conn, ledger, message, pane, expectedCommand, boundary, unsafeStrikes)
		}
		_ = conn.CloseNow()
		cancel()
		if stop {
			ClearPaneRuntimeState(pane)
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

func watchAgent(ctx context.Context, conn *websocket.Conn, pane proto.Pane, agentPID int, expectedCommand string, exited chan<- bool) {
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
			if replacement := findExpectedAgentPID(pane, expectedCommand); replacement > 0 && replacement != watched {
				watched = replacement
				continue
			}
			if safe := paneSafe(pane, expectedCommand); safe != nil && !*safe {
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

func handleMessage(ctx context.Context, conn *websocket.Conn, ledger *DeliveryLedger, data map[string]any, pane proto.Pane, expectedCommand string, boundary proto.CircleBoundary, unsafeStrikes int) (bool, int) {
	typ := stringValue(data, "type")
	if typ == "ping" {
		safe := paneSafe(pane, expectedCommand)
		info := detectPlacement()
		pong := map[string]any{"type": "pong", "circle": info.circle(boundary)}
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
	seen, done, err := ledger.Begin(ctx, stringValue(data, "delivery_id"))
	switch {
	case err != nil: // gave up waiting on the first copy's injection
		return false, unsafeStrikes
	case seen:
		sendDeliveryAck(ctx, conn, data, "accepted", DuplicateDetail)
		return false, unsafeStrikes
	}
	// Each outcome settles the claim before its receipt, which may block on a
	// dying socket; the deferred one is a backstop.
	defer done(false)
	from, to, text := firstNonempty(stringValue(data, "from_peer"), "unknown"), stringValue(data, "to_peer"), stringValue(data, "text")+formatAttachments(data["attachments"])
	injected := formatInboundMessage(from, stringValue(data, "from_role"), to, proto.InboundType(typ, data[proto.BriefKey]), stringValue(data, "correlation_id"), stringValue(data, "message_id"), text) + proto.RecallBlock(stringValue(data, "recall"))
	backend := firstNonempty(os.Getenv("REPOWIRE_BACKEND"), "claude-code")
	detail := "native runtime inbox unavailable"
	if backend == "claude-code" {
		socket := claudeMessagingSocket()
		if socket == "" {
			detail = "Claude native inbox unavailable; Claude Code 2.1.224 or newer is required"
		} else if err := injectClaudeInbox(socket, injected); err == nil {
			done(true)
			sendDeliveryAck(ctx, conn, data, "accepted", "claude inbox socket")
			return false, unsafeStrikes
		} else {
			detail = "Claude native inbox delivery failed: " + err.Error()
			errf("ws-hook: %s", detail)
		}
	} else {
		detail = "runtime " + backend + " has no native inbox transport"
	}
	done(false) // a repeat retries now, not after this receipt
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

// refusedHookCode is the daemon's refusal of this hook's pane claim (#1200,
// #1399), or "": its agent is not running in the pane, another hook holds
// the peer or pane, or the pane is on another tmux server. The hook stops on
// each.
func refusedHookCode(response map[string]any) string {
	if stringValue(response, "type") != "error" {
		return ""
	}
	switch code := stringValue(response, "code"); code {
	case "agent_not_in_pane", "unproven_takeover", "foreign_tmux_server":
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

// holdPaneLock takes pane's hook lock for the rest of this hook's life,
// waiting while an older hook still holds it: a hook started by a handover
// connects first, and the hook it replaced exits once the daemon refuses
// its next connect (#1399). The lock keeps a respawn from starting a second
// hook beside this one.
func holdPaneLock(pane proto.Pane) {
	lock, err := os.OpenFile(wsHookPath(pane, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) // held until exit; never closed
}

// clearOwnPaneState clears pane's hook state while it is still this hook's:
// a hook that a newer one replaced leaves the newer one's state alone. A
// hook without an epoch (its daemon gave none) clears as before.
func clearOwnPaneState(pane proto.Pane, epoch string) {
	if recorded := stringValue(ReadPaneRuntimeMetadata(pane), "hook_epoch"); epoch != "" && recorded != "" && recorded != epoch {
		return
	}
	ClearPaneRuntimeState(pane)
}
