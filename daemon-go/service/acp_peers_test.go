package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/acp"
	"github.com/repowire/repowire/daemon-go/birthcert"
	"github.com/repowire/repowire/daemon-go/internal/acptest"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// acpRegistryFake records what the plug tells the registry.
type acpRegistryFake struct {
	mu      sync.Mutex
	peers   map[proto.PeerID]*proto.Peer
	status  []string
	offline []string
	touches int
	// refuseClaims mints a fresh id even for a claimed one it knows.
	refuseClaims bool
}

func newACPRegistryFake() *acpRegistryFake {
	return &acpRegistryFake{peers: map[proto.PeerID]*proto.Peer{}}
}

func (r *acpRegistryFake) AllocateAndRegister(_ context.Context, p peer.AllocateParams) (proto.PeerID, proto.DisplayName, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := proto.PeerID(fmt.Sprintf("repow-acp-%d", len(r.peers)+1))
	if p.ClaimedPeerID != nil && r.peers[*p.ClaimedPeerID] != nil && !r.refuseClaims {
		id = *p.ClaimedPeerID // as the real registry reclaims a durable mapping
	}
	name := proto.DisplayName(filepath.Base(*p.Path) + "-" + string(p.Backend))
	r.peers[id] = &proto.Peer{PeerID: id, DisplayName: name, Backend: p.Backend, Circle: p.Circle, Role: p.Role, Path: *p.Path, AgentPID: p.AgentPID, Metadata: p.Metadata, Status: proto.StatusOnline}
	return id, name, nil
}

func (r *acpRegistryFake) GetPeer(id proto.PeerID) (*proto.Peer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.peers[id]
	return p, ok
}

func (r *acpRegistryFake) ReportStatus(_ context.Context, id proto.PeerID, s *proto.PeerStatus, ts *proto.TurnState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = append(r.status, string(*s)+"/"+string(*ts))
	return nil
}

func (r *acpRegistryFake) MarkOfflineWithReason(_ context.Context, id proto.PeerID, terminal bool, reason string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.offline = append(r.offline, fmt.Sprintf("%s:%v:%s", id, terminal, reason))
	if p := r.peers[id]; p != nil {
		p.Status = proto.StatusOffline
	}
	return 1, nil
}

func (r *acpRegistryFake) TouchLastSeen(context.Context, string, *string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.touches++
	return true, nil
}

func (r *acpRegistryFake) seen() (status, offline string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.status, ","), strings.Join(r.offline, ",")
}

// acpEvents keeps the correlation ids of the questions the plug asks.
type acpEvents struct {
	mu   sync.Mutex
	asks []string
}

func (e *acpEvents) AddEvent(_ context.Context, typ string, data map[string]any) string {
	if typ == "ask" {
		e.mu.Lock()
		e.asks = append(e.asks, fmt.Sprint(data["correlation_id"]))
		e.mu.Unlock()
	}
	return ""
}

func (e *acpEvents) question(t *testing.T) string {
	t.Helper()
	var cid string
	acpWait(t, "a permission question", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		if len(e.asks) > 0 {
			cid = e.asks[0]
		}
		return cid != ""
	})
	return cid
}

// chatLog collects the turns the plug records.
type chatLog struct {
	mu    sync.Mutex
	turns []string
	tools []string
}

func (c *chatLog) record(_ context.Context, _ proto.PeerID, role, text, _ string, tools []ChatToolCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turns = append(c.turns, role+": "+text)
	for _, tool := range tools {
		c.tools = append(c.tools, tool.Name)
	}
}

func (c *chatLog) waitFor(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	acpWait(t, fmt.Sprintf("%d chat turns", n), func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		out = append([]string(nil), c.turns...)
		return len(out) >= n
	})
	return out
}

// acpWait is waitFor with room for a child process under -race.
func acpWait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type acpRig struct {
	grants *ApprovalGrants
	plug   *ACPPeers
	reg    *acpRegistryFake
	asks   *AskTracker
	events *acpEvents
	chat   *chatLog
	dir    string
	store  *state.Store
	qs     *BlockingQuestions
}

func newACPRig(t *testing.T) *acpRig {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	rig := &acpRig{reg: newACPRegistryFake(), asks: NewAskTracker(0), events: &acpEvents{}, chat: &chatLog{}, dir: t.TempDir(), store: store}
	rig.grants = &ApprovalGrants{}
	rig.qs = NewBlockingQuestions(rig.asks, rig.events, rig.grants)
	rig.plug = NewACPPeers(rig.reg, store, rig.asks, rig.qs, rig.chat.record, "/usr/bin/true")
	t.Cleanup(func() { rig.plug.Close(context.Background()) })
	return rig
}

// restartDaemon closes the plug, as the daemon does at shutdown, and builds
// the next daemon's on the same store and registry.
func (r *acpRig) restartDaemon(t *testing.T) {
	t.Helper()
	r.plug.Close(context.Background())
	r.plug = NewACPPeers(r.reg, r.store, r.asks, r.qs, r.chat.record, "/usr/bin/true")
	t.Cleanup(func() { r.plug.Close(context.Background()) })
}

// adoptAll takes back every adoptable session, with the fake agent's env.
func (r *acpRig) adoptAll(t *testing.T) []ACPSpawned {
	t.Helper()
	adoptable, err := r.plug.Adoptable(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	var out []ACPSpawned
	for _, ad := range adoptable {
		ad.Spawn.Env = map[string]string{acptest.Env: "plain"}
		spawned, err := r.plug.Adopt(context.Background(), ad)
		if err != nil {
			t.Fatalf("adopt %s: %v", ad.PeerID, err)
		}
		out = append(out, spawned)
	}
	return out
}

func (r *acpRig) bindingStatus(t *testing.T, id proto.PeerID) state.BindingStatus {
	t.Helper()
	bindings, err := r.store.ListBindingsByPeer(context.Background(), string(id))
	if err != nil || len(bindings) != 1 {
		t.Fatalf("bindings of %s: %v %v", id, bindings, err)
	}
	return bindings[0].Status
}

// spawn starts the test binary as the fake agent in dir.
func (r *acpRig) spawn(t *testing.T, dir string) (ACPSpawned, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return r.plug.Spawn(context.Background(), ACPSpawn{
		Backend: proto.AgentAntigravity, Command: ShellQuote(exe), Path: dir, Circle: "dev", Role: proto.RoleAgent,
		Env: map[string]string{acptest.Env: "plain"},
	})
}

func (r *acpRig) mustSpawn(t *testing.T) (ACPSpawned, *acpPeer) {
	t.Helper()
	spawned, err := r.spawn(t, r.dir)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	return spawned, r.plug.get(spawned.PeerID)
}

func TestACPSpawnRegistersTheAgentWithAPidBoundIdentity(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	got, ok := rig.reg.GetPeer(spawned.PeerID)
	if !ok || got.Backend != proto.AgentAntigravity || got.AgentPID == nil || *got.AgentPID != p.proc.PID() {
		t.Fatalf("registered %+v, want antigravity with the agent's pid %d", got, p.proc.PID())
	}
	if got.Metadata["in_process"] != ACPInProcess || !proto.HasCapability(got.Metadata, proto.CapDeliveryReceipts) || RefusesFrames(got.Metadata) || wsRecipientWaits(&proto.Peer{Status: proto.StatusBusy, TurnState: proto.TurnWorking, Metadata: got.Metadata}) {
		t.Fatalf("metadata %v: the peer is in-process, reports receipts, and takes deliveries while busy", got.Metadata)
	}
	if !strings.Contains(spawned.SessionID, `"command":"/usr/bin/true"`) || !strings.Contains(spawned.SessionID, `"REPOWIRE_BACKEND"`) {
		t.Fatalf("the session was not opened with the repowire MCP server: %s", spawned.SessionID)
	}
	certs := birthcert.ForPID(string(proto.AgentAntigravity), p.proc.PID())
	if len(certs) != 1 || certs[0]["peer_id"] != string(spawned.PeerID) {
		t.Fatalf("certificate for the agent's pid: %v", certs)
	}
	if !rig.plug.Owns(got) || !rig.plug.Transport().Owns(spawned.PeerID) || !rig.plug.Transport().IsConnected(spawned.PeerID) {
		t.Fatal("the plug must own and carry the peer it spawned")
	}
}

func TestACPDeliveryIsTheNextPromptAndItsTurnIsRecorded(t *testing.T) {
	rig := newACPRig(t)
	spawned, _ := rig.mustSpawn(t)
	frame := map[string]any{"type": "notify", "from_peer": "alpha", "to_peer": string(spawned.DisplayName), "text": "build it", "delivery_id": "d1"}
	ack, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), spawned.PeerID, frame, time.Second)
	if err != nil || ack["status"] != "accepted" || ack["delivery_id"] != "d1" {
		t.Fatalf("ack %v, %v", ack, err)
	}
	turns := rig.chat.waitFor(t, 2)
	rendered := renderFrame(frame)
	if turns[0] != "user: "+rendered || turns[1] != "assistant: "+rendered {
		t.Fatalf("turns %q, want the rendered frame echoed", turns)
	}
	if !strings.Contains(rendered, "build it") || !strings.Contains(rendered, "alpha") {
		t.Fatalf("rendered %q lost the sender or the text", rendered)
	}
	acpWait(t, "the turn to end", func() bool { s, _ := rig.reg.seen(); return s == "busy/working,online/idle" })
}

func TestACPControlFramesAreNotPrompts(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	ack, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), spawned.PeerID, map[string]any{"type": "ping"}, time.Second)
	if ack != nil || err != nil || len(p.queue) != 0 {
		t.Fatalf("a ping became %v, %v, queue %d", ack, err, len(p.queue))
	}
	if _, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), "nobody", map[string]any{"type": "notify"}, time.Second); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("an unknown peer: %v", err)
	}
}

func TestACPAFullQueueRejectsLoudly(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	p.enqueue(acpTurn{text: "hang"}) // holds the worker
	acpWait(t, "the worker to take the turn", func() bool { return len(p.queue) == 0 })
	for i := 0; i < acpQueueSize; i++ {
		p.enqueue(acpTurn{text: "x"})
	}
	_, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), spawned.PeerID, map[string]any{"type": "notify", "text": "one more"}, time.Second)
	var rejected *DeliveryInjectionError
	if !errors.As(err, &rejected) || rejected.Status != "rejected" {
		t.Fatalf("a full queue answered %v", err)
	}
}

func TestACPPermissionIsTheHumansChoice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer Answer
		want   string
	}{
		{"allowed once", Answer{Outcome: "answered", OptionID: optionID(AllowOption)}, `"optionId":"yes"`},
		{"denied", Answer{Outcome: "denied"}, `"optionId":"no"`},
		{"timed out", Answer{Outcome: "timed_out"}, `"optionId":"no"`},
		{"for this session, from no human, allows once", Answer{Outcome: "answered", OptionID: optionID(AllowSessionOption)}, `"optionId":"yes"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newACPRig(t)
			spawned, p := rig.mustSpawn(t)
			p.enqueue(acpTurn{text: "permission"})
			cid := rig.events.question(t)
			ask, ok := rig.asks.Get(cid)
			if !ok || ask.Question["scope"] != "tool_permission" || ask.Text != "Run: go test ./...?" || ask.Question["metadata"].(map[string]any)["tool_name"] != "run_command" {
				t.Fatalf("question %+v", ask)
			}
			var options []string
			for _, o := range ask.Question["options"].([]any) {
				options = append(options, o.(map[string]any)["id"].(string)+"="+o.(map[string]any)["title"].(string))
			}
			if got := strings.Join(options, ","); got != "allow=Allow once,allow_session=Allow for this session" {
				t.Fatalf("options %s: a Claude-shaped approval, allow once first", got)
			}
			if _, err := rig.asks.Answer(context.Background(), cid, tc.answer); err != nil {
				t.Fatalf("answer: %v", err)
			}
			turns := rig.chat.waitFor(t, 2)
			if !strings.Contains(turns[1], tc.want) {
				t.Fatalf("the agent got %q, want %s", turns[1], tc.want)
			}
			if grants := rig.grants.List(string(spawned.PeerID)); len(grants) != 0 {
				t.Fatalf("only the human grants a session: %v", grants)
			}
		})
	}
}

// The human's "for this session" allows the tool now and answers its later
// requests in the session without asking again.
func TestACPAHumansSessionGrantAnswersTheToolsNextRequest(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	p.enqueue(acpTurn{text: "permission"})
	cid := rig.events.question(t)
	rig.grants.Intend(cid, "dashboard") // as the answer route does for the human
	if _, err := rig.asks.Answer(context.Background(), cid, Answer{Outcome: "answered", OptionID: optionID(AllowSessionOption)}); err != nil {
		t.Fatal(err)
	}
	p.enqueue(acpTurn{text: "permission"})
	turns := rig.chat.waitFor(t, 4)
	if !strings.Contains(turns[1], `"optionId":"yes"`) || !strings.Contains(turns[3], `"optionId":"yes"`) {
		t.Fatalf("turns %q: both requests allowed", turns)
	}
	rig.events.mu.Lock()
	asked := len(rig.events.asks)
	rig.events.mu.Unlock()
	if asked != 1 {
		t.Fatalf("the human was asked %d times, want once", asked)
	}
	if grants := rig.grants.List(string(spawned.PeerID)); len(grants) != 1 || grants[0].Tool != "Run: go test ./..." {
		t.Fatalf("grants %+v", grants)
	}
}

func TestACPACancelledTurnWithdrawsItsQuestion(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	p.enqueue(acpTurn{text: "permission"})
	cid := rig.events.question(t)
	if err := p.proc.Cancel(p.session); err != nil {
		t.Fatal(err)
	}
	acpWait(t, "the question to close", func() bool { ask, ok := rig.asks.Get(cid); return ok && ask.Closed })
	turns := rig.chat.waitFor(t, 2)
	if !strings.Contains(turns[1], `"cancelled"`) {
		t.Fatalf("the agent got %q, want cancelled", turns[1])
	}
}

func TestACPToolCallsAreRecordedWithTheTurn(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	p.enqueue(acpTurn{text: "tool"})
	turns := rig.chat.waitFor(t, 2)
	rig.chat.mu.Lock()
	defer rig.chat.mu.Unlock()
	if turns[1] != "assistant: done" || strings.Join(rig.chat.tools, ",") != "Read README" {
		t.Fatalf("turns %q tools %q", turns, rig.chat.tools)
	}
	if rig.reg.touches == 0 {
		t.Fatal("a working turn's updates must refresh last_seen")
	}
}

func TestACPOpenAsksAreRemindedOnceWhenATurnEnds(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	if _, err := rig.asks.Register(context.Background(), RegisterAskParams{FromPeerID: "alpha", FromPeerName: "alpha", ToPeerID: spawned.PeerID, ToPeerName: spawned.DisplayName, Text: "what changed?", CorrelationID: "ask-open1"}); err != nil {
		t.Fatal(err)
	}
	p.enqueue(acpTurn{text: "hi"})
	turns := rig.chat.waitFor(t, 4)
	if !strings.HasPrefix(turns[2], "user: You still have open asks") || !strings.Contains(turns[2], "ask-open1") || !strings.Contains(turns[2], "what changed?") {
		t.Fatalf("reminder turn %q", turns[2])
	}
	time.Sleep(200 * time.Millisecond)
	if got := rig.chat.waitFor(t, 4); len(got) != 4 {
		t.Fatalf("the reminder must not remind again: %q", got)
	}
}

func TestACPAgentThatExitsGoesOfflineReclaimable(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	p.enqueue(acpTurn{text: "exit"})
	acpWait(t, "the peer to go offline", func() bool { _, off := rig.reg.seen(); return off != "" })
	time.Sleep(100 * time.Millisecond) // room for a late status report
	if status, off := rig.reg.seen(); off != string(spawned.PeerID)+":false:acp_exited" || status != "busy/working" {
		t.Fatalf("offline %q, status %q: an exited agent's turn must not report it idle", off, status)
	}
	if rig.plug.Transport().IsConnected(spawned.PeerID) {
		t.Fatal("an exited agent is not connected")
	}
}

func TestACPStopPeerEndsTheAgentWithoutCallingItAnExit(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	peerRecord, _ := rig.reg.GetPeer(spawned.PeerID)
	if err := rig.plug.StopPeer(context.Background(), peerRecord); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.proc.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("the agent is still running")
	}
	time.Sleep(50 * time.Millisecond)
	if _, off := rig.reg.seen(); off != "" || rig.plug.Owns(peerRecord) {
		t.Fatalf("a stopped peer: offline %q, owned %v (the caller closes it)", off, rig.plug.Owns(peerRecord))
	}
	if err := rig.plug.StopPeer(context.Background(), peerRecord); err == nil {
		t.Fatal("stopping a peer the plug no longer runs must fail")
	}
}

func TestACPSignInIsTheUsersToDo(t *testing.T) {
	rig := newACPRig(t)
	dir := filepath.Join(t.TempDir(), "needs-auth")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.spawn(t, dir); !errors.Is(err, ErrACPSignIn) {
		t.Fatalf("spawn: %v", err)
	}
	if len(rig.reg.peers) != 0 {
		t.Fatalf("a failed spawn registered %v", rig.reg.peers)
	}
}

func TestACPCloseTakesEveryPeerOfflineAndRefusesNewOnes(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	rig.plug.Close(context.Background())
	<-p.proc.Exited()
	if _, off := rig.reg.seen(); off != string(spawned.PeerID)+":false:daemon_stopped" {
		t.Fatalf("offline %q", off)
	}
	if _, err := rig.spawn(t, rig.dir); err == nil {
		t.Fatal("a closed plug must refuse to spawn")
	}
}

func TestACPCertificateRenewsPastHalfLife(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cert := func(issued, expires time.Time) map[string]any {
		return map[string]any{"issued_at": issued.Format("2006-01-02T15:04:05.000Z"), "expires_at": expires.Format("2006-01-02T15:04:05.000Z")}
	}
	if pastHalfLife(cert(now.Add(-11*time.Hour), now.Add(13*time.Hour)), now) {
		t.Fatal("before half-life")
	}
	if !pastHalfLife(cert(now.Add(-12*time.Hour), now.Add(12*time.Hour)), now) {
		t.Fatal("at half-life")
	}
	if !pastHalfLife(nil, now) {
		t.Fatal("no certificate")
	}
}

func TestACPTurnRenewsAnAgingCertificate(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	p.mu.Lock()
	old := p.cert["nonce"]
	p.cert["issued_at"] = "2000-01-01T00:00:00.000Z"
	p.mu.Unlock()
	p.enqueue(acpTurn{text: "hi"})
	rig.chat.waitFor(t, 2)
	p.mu.Lock()
	renewed := p.cert["nonce"]
	p.mu.Unlock()
	if renewed == old || renewed == nil {
		t.Fatal("the turn must re-issue a certificate past half-life")
	}
	certs := birthcert.ForPID(string(proto.AgentAntigravity), p.proc.PID())
	if len(certs) != 1 || certs[0]["nonce"] != renewed {
		t.Fatalf("the renewed certificate must replace the kept one: %v", certs)
	}
}

func TestACPEnvironDropsTheDaemonsPane(t *testing.T) {
	got := acpEnviron([]string{"PATH=/bin", "TMUX=/tmp/s,1,0", "TMUX_PANE=%3", "TMUXX=keep"})
	if strings.Join(got, " ") != "PATH=/bin TMUXX=keep" {
		t.Fatalf("env %v", got)
	}
}

func optionID(id string) *string { return &id }

func TestACPArgvPutsAcpAfterTheProgram(t *testing.T) {
	for command, want := range map[string]string{
		"agy":                                "agy acp",
		"agy --dangerously-skip-permissions": "agy acp --dangerously-skip-permissions",
		"agy --model 'gemini 3'":             "agy acp --model|gemini 3",
		"env FOO=1 BAR=2 agy --fast":         "env FOO=1 BAR=2 agy acp --fast",
	} {
		argv, err := acpArgv(command)
		got := strings.Join(argv, " ")
		if strings.Contains(want, "|") {
			got = strings.Join(argv[:2], " ") + " " + strings.Join(argv[2:], "|")
		}
		if err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", command, got, err, want)
		}
	}
	for _, bad := range []string{"", "env FOO=1", "agy 'unclosed"} {
		if _, err := acpArgv(bad); err == nil {
			t.Errorf("%q must not parse", bad)
		}
	}
}

func TestACPShimTalksToTheDaemonThatStartedIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(home, "daemon.yaml"))
	got := map[string]string{}
	for _, v := range shimEnv(proto.AgentAntigravity) {
		got[v.Name] = v.Value
	}
	if got["REPOWIRE_BACKEND"] != "antigravity" || got["REPOWIRE_CONFIG"] != filepath.Join(home, "daemon.yaml") || got["HOME"] != home || len(got) != 3 {
		t.Fatalf("shim env %v", got)
	}
}

// "For this session" is the daemon's grant, never the agent's own
// allow_always, which would outlive the session the human chose.
// Whatever order agy lists its options in, either allow answers its
// allow_once (the session grant stands in for allow_always) and a refusal
// answers its reject_once, never a standing reject_always.
func TestACPSessionAllowIsTheAgentsAllowOnce(t *testing.T) {
	for _, tc := range []struct {
		answer Answer
		want   string
	}{
		{Answer{Outcome: "answered", OptionID: optionID(AllowSessionOption)}, "once"},
		{Answer{Outcome: "answered", OptionID: optionID(AllowOption)}, "once"},
		{Answer{Outcome: "denied"}, "no"},
	} {
		rig := newACPRig(t)
		_, p := rig.mustSpawn(t)
		got := make(chan acp.PermissionOutcome, 1)
		go func() {
			got <- p.permission(context.Background(), acp.PermissionRequest{
				SessionID: p.session, ToolCall: acp.ToolCall{ID: "t9", Title: "Edit file"},
				Options: []acp.PermissionOption{{ID: "always", Name: "Always", Kind: "allow_always"}, {ID: "never", Name: "Never", Kind: "reject_always"}, {ID: "once", Name: "Once", Kind: "allow_once"}, {ID: "no", Name: "No", Kind: "reject_once"}},
			})
		}()
		cid := rig.events.question(t)
		if _, err := rig.asks.Answer(context.Background(), cid, tc.answer); err != nil {
			t.Fatal(err)
		}
		if out := <-got; out.OptionID != tc.want {
			t.Fatalf("%+v: the agent got %q, want %q", tc.answer, out.OptionID, tc.want)
		}
	}
}

// A request with nothing to allow is refused without asking anyone.
func TestACPRequestWithNoAllowIsRefusedUnasked(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	out := p.permission(context.Background(), acp.PermissionRequest{
		SessionID: p.session, ToolCall: acp.ToolCall{ID: "t9", Title: "Edit file"},
		Options: []acp.PermissionOption{{ID: "no", Name: "No", Kind: "reject_once"}},
	})
	rig.events.mu.Lock()
	asked := len(rig.events.asks)
	rig.events.mu.Unlock()
	if out.OptionID != "no" || asked != 0 {
		t.Fatalf("got %q after %d questions, want a refusal unasked", out.OptionID, asked)
	}
}

// A configured antigravity command is used as written: a plain `agy` stays
// plain (its tool calls are the human's questions), and a missing entry is
// refused rather than filled in with the bypass template.
func TestACPConfiguredAgyIsUsedVerbatimAndNeverFilledIn(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plain := NewSpawnService(nil, nil, map[proto.AgentType]string{proto.AgentAntigravity: "agy"}, []string{t.TempDir()}).WithRuntimeConfig(nil, map[string]string{"PATH": bin})
	command, err := plain.ResolveCommand(proto.AgentAntigravity, nil)
	if err != nil || command != "agy" {
		t.Fatalf("resolved %q, %v; want the configured plain agy", command, err)
	}
	if argv, _ := acpArgv(command); strings.Join(argv, " ") != "agy acp" {
		t.Fatalf("argv %v: a plain agy must not gain flags", argv)
	}
	missing := NewSpawnService(nil, nil, map[proto.AgentType]string{proto.AgentCodex: "codex"}, []string{t.TempDir()}).WithRuntimeConfig(nil, map[string]string{"PATH": bin})
	var spawnErr *SpawnError
	if command, err := missing.ResolveCommand(proto.AgentAntigravity, nil); !errors.As(err, &spawnErr) || spawnErr.Status != 422 || command != "" {
		t.Fatalf("no antigravity entry resolved %q, %v; want 422, not the default", command, err)
	}
}

// A permission question says what the call does, as agy asks it: the
// kind's verb, then the command or the absolute paths, never agy's title
// (relative to its cwd, with no verb) unless nothing else is there.
func TestACPPermissionSaysWhatTheCallDoes(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	at := func(paths ...string) []acp.Location {
		out := []acp.Location{}
		for _, p := range paths {
			out = append(out, acp.Location{Path: p})
		}
		return out
	}
	for _, tc := range []struct {
		name string
		call acp.ToolCall
		want string
	}{
		{"read outside its cwd", acp.ToolCall{Kind: "read", Name: "read_file", Title: "File ../home/.repowire/attachments/a1.txt", Locations: at("/h/.repowire/attachments/a1.txt"), RawInput: raw(`{"Path":"/h/.repowire/attachments/a1.txt"}`)}, "Read /h/.repowire/attachments/a1.txt"},
		{"edit", acp.ToolCall{Kind: "edit", Name: "edit_file", Title: "File notes.txt", Locations: at("/w/notes.txt")}, "Edit /w/notes.txt"},
		{"an empty location", acp.ToolCall{Kind: "edit", Title: "File a.txt", Locations: at("", "/w/a.txt")}, "Edit /w/a.txt"},
		{"delete", acp.ToolCall{Kind: "delete", Title: "File old.txt", Locations: at("/w/old.txt")}, "Delete /w/old.txt"},
		{"move", acp.ToolCall{Kind: "move", Title: "a to b", Locations: at("/w/a", "/w/b")}, "Move /w/a, /w/b"},
		{"search", acp.ToolCall{Kind: "search", Title: "grep TODO", Locations: at("/w")}, "Search /w"},
		{"execute", acp.ToolCall{Kind: "execute", Name: "run_command", Title: "echo hi > made.txt", RawInput: raw(`{"CommandLine":"echo hi > made.txt","toolSummary":"Write hi"}`)}, "Run: echo hi > made.txt"},
		{"execute, command elsewhere", acp.ToolCall{Kind: "execute", Title: "tests", RawInput: raw(`{"command":"go test"}`)}, "Run: go test"},
		{"execute, no input", acp.ToolCall{Kind: "execute", Title: "go vet"}, "Run: go vet"},
		{"fetch", acp.ToolCall{Kind: "fetch", Title: "docs", RawInput: raw(`{"url":"https://example.com/a"}`)}, "Fetch https://example.com/a"},
		{"a kind with no verb", acp.ToolCall{Kind: "think", Title: "Plan the change"}, "Allow Plan the change"},
		{"an unknown kind", acp.ToolCall{Kind: "other", Name: "mcp_tool", Locations: at("/w/x")}, "Allow mcp_tool"},
		{"nothing at all", acp.ToolCall{}, "Allow a tool call"},
	} {
		if got := permissionAction(tc.call); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A session grant for reading a file does not answer an edit of it, nor
// one command another: the grant is the action, not agy's title.
func TestACPSessionGrantIsTheAction(t *testing.T) {
	read := acp.ToolCall{Kind: "read", Title: "File notes.txt", Locations: []acp.Location{{Path: "/w/notes.txt"}}}
	edit := acp.ToolCall{Kind: "edit", Title: "File notes.txt", Locations: []acp.Location{{Path: "/w/notes.txt"}}}
	if permissionAction(read) == permissionAction(edit) {
		t.Fatal("a read and an edit of one file share a grant")
	}
}

// A daemon restart takes the agent's session back: the same peer_id and
// session, loaded in a new process that remembers the conversation, whose
// replayed history is not recorded as a new turn.
func TestACPDaemonRestartTakesTheSessionBack(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	oldPID := p.proc.PID()
	p.enqueue(acpTurn{text: "PELICAN-7319"})
	rig.chat.waitFor(t, 2)
	rig.restartDaemon(t)
	if got := rig.bindingStatus(t, spawned.PeerID); got != state.BindingActive {
		t.Fatalf("binding %s after shutdown, want active", got)
	}

	adopted := rig.adoptAll(t)
	if len(adopted) != 1 || adopted[0].PeerID != spawned.PeerID || adopted[0].SessionID != spawned.SessionID {
		t.Fatalf("adopted %+v, want %s in session %s", adopted, spawned.PeerID, spawned.SessionID)
	}
	q := rig.plug.get(spawned.PeerID)
	if q == nil || q.proc.PID() == oldPID || q.spec.Command != p.spec.Command || q.spec.Circle != "dev" || q.spec.Role != proto.RoleAgent {
		t.Fatalf("adopted peer %+v: a new process with the same command, circle and role", q)
	}
	q.enqueue(acpTurn{text: "recall"})
	turns := rig.chat.waitFor(t, 4)
	if !strings.Contains(turns[3], "PELICAN-7319") {
		t.Fatalf("turns %q: the loaded session remembers the conversation", turns)
	}
	for _, turn := range turns {
		if strings.Contains(turn, "history") {
			t.Fatalf("turns %q: replayed history was recorded as a turn", turns)
		}
	}
	if again, _ := rig.plug.Adoptable(context.Background(), ""); len(again) != 1 {
		t.Fatalf("adoptable %v: one binding, still active", again)
	}
}

// Only what the daemon was running comes back: a killed peer, one whose
// agent ended on its own, and another machine's are not taken back.
func TestACPOnlyRunningSessionsAreTakenBack(t *testing.T) {
	rig := newACPRig(t)
	killed, _ := rig.mustSpawn(t)
	exited, p := rig.mustSpawn(t)
	if err := rig.plug.StopPeer(context.Background(), &proto.Peer{PeerID: killed.PeerID}); err != nil {
		t.Fatal(err)
	}
	p.enqueue(acpTurn{text: "exit"})
	acpWait(t, "the agent to exit", func() bool { return rig.plug.get(exited.PeerID) == nil })
	acpWait(t, "its binding to be lost", func() bool { return rig.bindingStatus(t, exited.PeerID) == state.BindingLost })
	if got := rig.bindingStatus(t, killed.PeerID); got != state.BindingArchived {
		t.Fatalf("killed: %s, want archived", got)
	}
	elsewhere, _ := rig.mustSpawn(t)
	rig.restartDaemon(t)
	if adoptable, _ := rig.plug.Adoptable(context.Background(), "another-host"); len(adoptable) != 0 {
		t.Fatalf("another machine adopts %v", adoptable)
	}
	if adoptable, _ := rig.plug.Adoptable(context.Background(), ""); len(adoptable) != 1 || adoptable[0].PeerID != elsewhere.PeerID {
		t.Fatalf("adoptable %v, want only %s", adoptable, elsewhere.PeerID)
	}
}

// A session the agent no longer has is marked lost, not retried forever; a
// registry that will not give the peer its id back fails the adoption and
// leaves no stray peer online.
func TestACPAdoptionThatCannotComeBackFailsLoud(t *testing.T) {
	rig := newACPRig(t)
	lost := filepath.Join(t.TempDir(), "lost")
	if err := os.Mkdir(lost, 0o700); err != nil {
		t.Fatal(err)
	}
	gone, err := rig.spawn(t, lost)
	if err != nil {
		t.Fatal(err)
	}
	rig.restartDaemon(t)
	adoptable, _ := rig.plug.Adoptable(context.Background(), "")
	adoptable[0].Spawn.Env = map[string]string{acptest.Env: "plain"}
	if _, err := rig.plug.Adopt(context.Background(), adoptable[0]); err == nil || !strings.Contains(err.Error(), "session/load") {
		t.Fatalf("adopting a gone session: %v", err)
	}
	if got := rig.bindingStatus(t, gone.PeerID); got != state.BindingLost {
		t.Fatalf("binding %s, want lost", got)
	}

	kept, _ := rig.mustSpawn(t)
	rig.restartDaemon(t)
	rig.reg.mu.Lock()
	rig.reg.refuseClaims = true
	rig.reg.mu.Unlock()
	adoptable, _ = rig.plug.Adoptable(context.Background(), "")
	adoptable[0].Spawn.Env = map[string]string{acptest.Env: "plain"}
	if _, err := rig.plug.Adopt(context.Background(), adoptable[0]); err == nil || adoptable[0].PeerID != kept.PeerID {
		t.Fatalf("an adoption under another id succeeded: %v", err)
	}
	rig.reg.mu.Lock()
	defer rig.reg.mu.Unlock()
	if last := rig.reg.offline[len(rig.reg.offline)-1]; !strings.HasSuffix(last, ":true:acp_spawn_failed") || strings.HasPrefix(last, string(kept.PeerID)+":") {
		t.Fatalf("offline %v: the stray id is closed, the kept one untouched", rig.reg.offline)
	}
}

// Restart is the same take-back without a daemon restart: a new process,
// the same peer_id and session, the conversation remembered.
func TestACPRestartLoadsTheSessionInANewProcess(t *testing.T) {
	rig := newACPRig(t)
	spawned, p := rig.mustSpawn(t)
	p.enqueue(acpTurn{text: "PELICAN-7319"})
	rig.chat.waitFor(t, 2)
	restarted, err := rig.plug.Restart(context.Background(), spawned.PeerID)
	if err != nil || restarted.PeerID != spawned.PeerID || restarted.SessionID != spawned.SessionID {
		t.Fatalf("restart %+v %v", restarted, err)
	}
	q := rig.plug.get(spawned.PeerID)
	if q == nil || q.proc.PID() == p.proc.PID() {
		t.Fatal("restart kept the old process")
	}
	q.enqueue(acpTurn{text: "recall"})
	if turns := rig.chat.waitFor(t, 4); !strings.Contains(turns[3], "PELICAN-7319") {
		t.Fatalf("turns %q", turns)
	}
	if got := rig.bindingStatus(t, spawned.PeerID); got != state.BindingActive {
		t.Fatalf("binding %s after restart, want active", got)
	}
}

// A daemon that stops while it takes sessions back keeps them for the next.
func TestACPAdoptionCutShortByShutdownKeepsTheSession(t *testing.T) {
	rig := newACPRig(t)
	spawned, _ := rig.mustSpawn(t)
	rig.restartDaemon(t)
	adoptable, _ := rig.plug.Adoptable(context.Background(), "")
	rig.plug.Close(context.Background())
	if _, err := rig.plug.Adopt(context.Background(), adoptable[0]); !errors.Is(err, ErrACPStopping) {
		t.Fatalf("adopt on a stopping daemon: %v", err)
	}
	if got := rig.bindingStatus(t, spawned.PeerID); got != state.BindingActive {
		t.Fatalf("binding %s, want active for the next daemon", got)
	}
}

// The plug writes each session's transcript: the prompt with its frame's
// ids, the turn's updates and its end. A restart's replayed history is not
// written again, and the binding names the file.
func TestACPTranscriptRecordsTurnsOnce(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	rig := newACPRig(t)
	spawned, _ := rig.mustSpawn(t)
	if _, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), spawned.PeerID, map[string]any{
		"type": "notify", "from_peer": "alpha", "to_peer": "w", "text": "edit", "message_id": "msg-7", "correlation_id": "c-7",
	}, 0); err != nil {
		t.Fatal(err)
	}
	rig.chat.waitFor(t, 2)
	if _, err := rig.plug.Restart(context.Background(), spawned.PeerID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ACPTranscriptDir(), ACPTranscriptName(spawned.SessionID))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	var prompt map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		types = append(types, entry["type"].(string))
		if entry["type"] == "prompt" {
			prompt = entry
		}
		if entry["session_id"] != spawned.SessionID || entry["ts"] == nil {
			t.Fatalf("line %v: every line names its session and time", entry)
		}
	}
	if got := strings.Join(types, ","); got != "prompt,update,update,update,turn_end" {
		t.Fatalf("lines %s: one turn, written once (the load's replay is not)", got)
	}
	if prompt["message_id"] != "msg-7" || prompt["correlation_id"] != "c-7" || prompt["kind"] != "delivery" || !strings.Contains(prompt["text"].(string), "edit") {
		t.Fatalf("prompt %v", prompt)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("transcript mode %v", info.Mode())
	}
	bindings, _ := rig.store.ListBindingsByPeer(context.Background(), string(spawned.PeerID))
	if len(bindings) != 1 || bindings[0].RuntimeSourceURI == nil || *bindings[0].RuntimeSourceURI != ACPSourceURI(spawned.SessionID) {
		t.Fatalf("bindings %+v", bindings)
	}
}

func TestACPTranscriptNamesAreSafe(t *testing.T) {
	if got := ACPTranscriptName("fc2460e1-e11f-48a7-b01a-53374d991822"); got != "fc2460e1-e11f-48a7-b01a-53374d991822.jsonl" {
		t.Fatalf("uuid %s", got)
	}
	for _, id := range []string{"../../etc/passwd", "..", "a/b", ""} {
		if got := ACPTranscriptName(id); strings.ContainsAny(got, "/") || strings.HasPrefix(got, ".") || len(got) != 64+len(".jsonl") {
			t.Fatalf("%q named %q", id, got)
		}
	}
}

type failingBindings struct{}

func (failingBindings) ActiveBindingsOf(context.Context, string) ([]*state.SessionBinding, error) {
	return nil, errors.New("locked")
}

// A transcript stays while its session can come back, then a content
// lifetime past its last write, whatever ended the session.
func TestACPTranscriptsExpireWhenTheirSessionCannotComeBack(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	ctx := context.Background()
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	observe := func(peer, session string, status state.BindingStatus) {
		path, source := "/w", ACPSourceURI(session)
		if _, err := store.UpsertObservation(ctx, state.Observation{PeerID: &peer, Backend: "antigravity", ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
			Status: status, Metadata: map[string]any{"container": ACPInProcess}}); err != nil {
			t.Fatal(err)
		}
	}
	observe("p-run", "running", state.BindingActive)
	observe("p-kill", "killed", state.BindingArchived)
	observe("p-lost", "lost", state.BindingLost)
	dir := ACPTranscriptDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour)
	files := map[string]time.Time{
		ACPTranscriptName("running"): old, ACPTranscriptName("killed"): old, ACPTranscriptName("lost"): old,
		ACPTranscriptName("orphan"): old, ACPTranscriptName("fresh"): now.Add(-time.Hour), "notes.txt": old,
	}
	for name, at := range files {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	left := func() string {
		entries, _ := os.ReadDir(dir)
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return strings.Join(names, ",")
	}
	week := state.RetentionPolicy{Content: 7 * 24 * time.Hour}
	if got := ExpireACPTranscripts(failingBindings{})(ctx, week, now); got["acp_transcripts.delete"] != 0 || strings.Count(left(), ",") != 5 {
		t.Fatalf("a failed lookup deleted %v: %s", got, left())
	}
	if got := ExpireACPTranscripts(store)(ctx, state.RetentionPolicy{}, now); got["acp_transcripts.delete"] != 0 {
		t.Fatalf("no retention deleted %v", got)
	}
	got := ExpireACPTranscripts(store)(ctx, week, now)
	if want := strings.Join([]string{ACPTranscriptName("fresh"), "notes.txt", ACPTranscriptName("running")}, ","); got["acp_transcripts.delete"] != 3 || left() != want {
		t.Fatalf("deleted %v, left %s: want %s", got, left(), want)
	}
}

// End to end: a killed peer's transcript stays for the grace period, then
// the sweep removes it.
func TestAKilledACPPeersTranscriptGoesAfterTheGrace(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	rig := newACPRig(t)
	ctx := context.Background()
	spawned, _ := rig.mustSpawn(t)
	file := filepath.Join(ACPTranscriptDir(), ACPTranscriptName(spawned.SessionID))
	if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pass, week := ExpireACPTranscripts(rig.store), state.RetentionPolicy{Content: 7 * 24 * time.Hour}
	later := time.Now().Add(8 * 24 * time.Hour)
	if pass(ctx, week, later); !exists(file) {
		t.Fatal("a running session's transcript expired")
	}
	if err := rig.plug.StopPeer(ctx, &proto.Peer{PeerID: spawned.PeerID}); err != nil {
		t.Fatal(err)
	}
	if pass(ctx, week, time.Now()); !exists(file) {
		t.Fatal("a killed session's transcript went before the grace")
	}
	if pass(ctx, week, later); exists(file) {
		t.Fatal("a killed session's transcript outlived the grace")
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// An adopt claims its conversation (#1197): a second adopt of it is refused
// until the first ends; an active binding's conversation is its peer's (the
// daemon takes it back at start); a lost or killed one's is free.
func TestAnAdoptClaimsItsConversation(t *testing.T) {
	ctx := context.Background()
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	observe := func(peer, session string, status state.BindingStatus) {
		path, source := "/w", ACPSourceURI(session)
		if _, err := store.UpsertObservation(ctx, state.Observation{PeerID: &peer, Backend: "antigravity", ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
			Status: status, Metadata: map[string]any{"container": ACPInProcess}}); err != nil {
			t.Fatal(err)
		}
	}
	observe("p-run", "running", state.BindingActive)
	observe("p-lost", "lost", state.BindingLost)
	observe("p-kill", "killed", state.BindingArchived)
	a := NewACPPeers(nil, store, nil, nil, nil, "/usr/bin/true")
	release, err := a.claimSession(ctx, proto.AgentAntigravity, "outside", "")
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	var owned *ACPSessionOwnedError
	if _, err := a.claimSession(ctx, proto.AgentAntigravity, "outside", ""); !errors.As(err, &owned) || owned.Peer != "" {
		t.Fatalf("a second adopt while the first runs: %v", err)
	}
	release()
	if again, err := a.claimSession(ctx, proto.AgentAntigravity, "outside", ""); err != nil {
		t.Fatalf("after the first ended: %v", err)
	} else {
		again()
	}
	if _, err := a.claimSession(ctx, proto.AgentAntigravity, "running", ""); !errors.As(err, &owned) || owned.Peer != "p-run" {
		t.Fatalf("an active binding's conversation: %v", err)
	}
	// A conversation a live peer of the plug runs is its own, even when its
	// binding row was never written (the write failed or was cut short).
	a.peers["p-live"] = &acpPeer{backend: proto.AgentAntigravity, session: "live-unbound"}
	if _, err := a.claimSession(ctx, proto.AgentAntigravity, "live-unbound", ""); !errors.As(err, &owned) || owned.Peer != "p-live" {
		t.Fatalf("a live peer's conversation: %v", err)
	}
	delete(a.peers, "p-live")
	for _, session := range []string{"lost", "killed"} {
		if r, err := a.claimSession(ctx, proto.AgentAntigravity, session, ""); err != nil {
			t.Fatalf("%s: %v", session, err)
		} else {
			r()
		}
	}
}

// A close that lands while agy exits stays a close: the exit's lost never
// overwrites a binding the close archived (#1298 review).
func TestAnExitAfterACloseLeavesTheConversationArchived(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	a := &ACPPeers{store: store}
	p := &acpPeer{plug: a, id: "repow-dev-racer", spec: ACPSpawn{Backend: proto.AgentAntigravity, Path: "/work", Circle: "dev"}, session: "s-race"}
	a.bind(ctx, p.id, p.spec, p.session, state.BindingActive, "")
	a.Retire(ctx, p.id) // the close, before the exit is written
	a.markLost(ctx, p.id, p.spec, p.session, "acp_exited")
	if b, _ := store.GetByRuntimeSession(ctx, "s-race", nil, nil); b == nil || b.Status != state.BindingArchived {
		t.Fatalf("binding after the exit = %+v, want archived", b)
	}
	// A late exit of a closed peer whose conversation was adopted again (a
	// new peer's active binding) leaves the new peer's binding alone.
	newer := &acpPeer{plug: a, id: "repow-dev-newer", spec: p.spec, session: "s-race"}
	a.bind(ctx, newer.id, newer.spec, newer.session, state.BindingActive, "")
	a.markLost(ctx, p.id, p.spec, p.session, "acp_exited")
	if b, _ := store.GetByRuntimeSession(ctx, "s-race", nil, nil); b == nil || b.Status != state.BindingActive || *b.PeerID != string(newer.id) {
		t.Fatalf("binding after the old peer's late exit = %+v, want the new peer's, active", b)
	}
	// Without a close, an exit is lost.
	q := &acpPeer{plug: a, id: "repow-dev-exited", spec: p.spec, session: "s-exit"}
	a.bind(ctx, q.id, q.spec, q.session, state.BindingActive, "")
	a.markLost(ctx, q.id, q.spec, q.session, "acp_exited")
	if b, _ := store.GetByRuntimeSession(ctx, "s-exit", nil, nil); b == nil || b.Status != state.BindingLost {
		t.Fatalf("binding after a plain exit = %+v, want lost", b)
	}
}

// An operator close that lands around a spawn's publish stands: a peer
// published just before it is stopped by Retire, and one still starting
// when it lands is never published. The marker lives only while a start
// runs, so closes never accumulate (#1298 review).
func TestAnOperatorCloseStandsAgainstAStartingSpawn(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	spawned, ap := r.mustSpawn(t)
	r.plug.Retire(ctx, spawned.PeerID) // the close, after the publish
	if r.plug.get(spawned.PeerID) != nil {
		t.Fatal("a peer closed after its publish is still running")
	}
	select {
	case <-ap.proc.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("the closed peer's agent never stopped")
	}
	if got := r.bindingStatus(t, spawned.PeerID); got != state.BindingArchived {
		t.Fatalf("binding = %s, want archived", got)
	}

	// The close lands while the next spawn is starting.
	var closed proto.PeerID
	r.plug.beforePublish = func(id proto.PeerID) {
		closed = id
		r.plug.Retire(ctx, id)
	}
	if _, err := r.spawn(t, r.dir); err == nil || !strings.Contains(err.Error(), "closed while it was starting") {
		t.Fatalf("a spawn closed while starting: %v", err)
	}
	r.plug.beforePublish = nil
	if closed == "" || r.plug.get(closed) != nil {
		t.Fatalf("%s was published after its close", closed)
	}
	r.plug.mu.Lock()
	left := len(r.plug.starting)
	r.plug.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d start markers outlived their starts", left)
	}
}

// Two spellings of one directory are one directory: a symlink, or a case
// difference on a case-insensitive volume (#1298 review).
func TestSameDirComparesTheDirectoryNotItsSpelling(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "App")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if !sameDir(real, link) {
		t.Fatal("a symlink to the directory is not the directory")
	}
	other := filepath.Join(dir, "Other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if sameDir(real, other) {
		t.Fatal("two directories compare as one")
	}
	lower := filepath.Join(dir, "app")
	if _, err := os.Stat(lower); err == nil { // a case-insensitive volume
		if !sameDir(real, lower) {
			t.Fatal("on a case-insensitive volume, App and app are one directory")
		}
	}
}

// A turn that fails while the agent stays up still tells the hub its prompt
// queue is empty, so mail waiting in the store goes next (#1298 review).
func TestAFailedTurnStillReportsADrainedQueue(t *testing.T) {
	r := newACPRig(t)
	drained := make(chan proto.PeerID, 4)
	r.plug.OnDrained(func(id proto.PeerID) { drained <- id })
	spawned, ap := r.mustSpawn(t)
	if !ap.enqueue(acpTurn{text: "fail"}) {
		t.Fatal("enqueue")
	}
	select {
	case id := <-drained:
		if id != spawned.PeerID {
			t.Fatalf("drained %s, want %s", id, spawned.PeerID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a failed turn never reported its drained queue")
	}
}

// A stop that finishes after the conversation was taken over by another
// peer leaves that peer's binding alone (#1298 review).
func TestALateStopNeverArchivesAReplacementsBinding(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	spawned, ap := r.mustSpawn(t)
	r.plug.bind(ctx, "p-new", ap.spec, ap.session, state.BindingActive, "") // the re-adopt
	if err := r.plug.StopPeer(ctx, &proto.Peer{PeerID: spawned.PeerID}); err != nil {
		t.Logf("stop: %v", err)
	}
	if got := r.bindingStatus(t, "p-new"); got != state.BindingActive {
		t.Fatalf("the replacement's binding = %s, want active", got)
	}
}
