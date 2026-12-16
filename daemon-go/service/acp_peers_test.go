package service

import (
	"context"
	"database/sql"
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
	fresh   []bool // each registration's FreshPeerID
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
	r.fresh = append(r.fresh, p.FreshPeerID)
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
	dbPath string
}

func newACPRig(t *testing.T) *acpRig {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dbPath := filepath.Join(t.TempDir(), "state.db")
	store := statetest.NewStore(t, dbPath)
	rig := &acpRig{reg: newACPRegistryFake(), asks: NewAskTracker(0), events: &acpEvents{}, chat: &chatLog{}, dir: t.TempDir(), store: store, dbPath: dbPath}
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
	if err != nil || ack["status"] != "queued" || ack["delivery_id"] != "d1" {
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
	rows, _ := rig.store.ListDeliveries(context.Background(), string(p.id), 10, time.Time{})
	if ack != nil || err != nil || len(rows) != 0 {
		t.Fatalf("a ping became %v, %v, inbox %d", ack, err, len(rows))
	}
	if _, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), "nobody", map[string]any{"type": "notify"}, time.Second); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("an unknown peer: %v", err)
	}
}

// A full inbox refuses the next delivery loudly and keeps every row it
// already accepted: nothing is dropped to make room (#1433).
func TestACPAFullInboxRejectsLoudly(t *testing.T) {
	rig := newACPRig(t)
	rig.plug.WithQueueConfig(0, 3)
	_, p := rig.mustSpawn(t)
	acpSend(t, p, "hang") // holds the worker
	acpWait(t, "the worker to take the turn", func() bool {
		rows, _ := rig.store.ListDeliveries(context.Background(), string(p.id), 10, time.Time{})
		return len(rows) == 0
	})
	for i := 0; i < 3; i++ {
		acpSend(t, p, fmt.Sprintf("x%d", i))
	}
	_, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), p.id, map[string]any{"type": "notify", "text": "one more"}, time.Second)
	var rejected *DeliveryInjectionError
	if !errors.As(err, &rejected) || rejected.Status != "rejected" || rejected.Detail != "the agent's inbox is full" {
		t.Fatalf("a full inbox answered %v", err)
	}
	rows, _ := rig.store.ListDeliveries(context.Background(), string(p.id), 10, time.Time{})
	if len(rows) != 3 || rows[0].Text != "x0" || rows[2].Text != "x2" {
		t.Fatalf("inbox %+v, want x0..x2 kept in order", rows)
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
			acpSend(t, p, "permission")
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
	acpSend(t, p, "permission")
	cid := rig.events.question(t)
	rig.grants.Intend(cid, "dashboard") // as the answer route does for the human
	if _, err := rig.asks.Answer(context.Background(), cid, Answer{Outcome: "answered", OptionID: optionID(AllowSessionOption)}); err != nil {
		t.Fatal(err)
	}
	acpSend(t, p, "permission")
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
	acpSend(t, p, "permission")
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
	acpSend(t, p, "tool")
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
	acpSend(t, p, "hi")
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
	acpSend(t, p, "exit")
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
	acpSend(t, p, "hi")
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
	acpSend(t, p, "PELICAN-7319")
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
	acpSend(t, q, "recall")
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
	acpSend(t, p, "exit")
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
	acpSend(t, p, "PELICAN-7319")
	rig.chat.waitFor(t, 2)
	restarted, err := rig.plug.Restart(context.Background(), spawned.PeerID)
	if err != nil || restarted.PeerID != spawned.PeerID || restarted.SessionID != spawned.SessionID {
		t.Fatalf("restart %+v %v", restarted, err)
	}
	q := rig.plug.get(spawned.PeerID)
	if q == nil || q.proc.PID() == p.proc.PID() {
		t.Fatal("restart kept the old process")
	}
	acpSend(t, q, "recall")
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

// acpSend delivers text to p as a notify through its transport, as the
// router does: appended to its inbox, run in order.
func acpSend(t *testing.T, p *acpPeer, text string) {
	t.Helper()
	ack, err := acpTransport{p.plug}.SendAndWaitDeliveryAck(context.Background(), p.id, map[string]any{"type": "notify", "from_peer": "tester", "text": text}, time.Second)
	if err != nil || ack["status"] != "queued" {
		t.Fatalf("send %q: %v %v", text, ack, err)
	}
}

// Each inbox row's trace says it was queued in the agent's inbox when
// accepted and when its turn started; a row that expires while it waits is
// reported expired, as the queue reports it, and never runs (#1433).
func TestACPInboxTracesAcceptanceTurnStartAndExpiry(t *testing.T) {
	rig := newACPRig(t)
	rig.plug.WithQueueConfig(0.5, 10)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	send := func(text string) string {
		t.Helper()
		ack, err := rig.plug.Transport().SendAndWaitDeliveryAck(ctx, p.id, map[string]any{"type": "notify", "from_peer": "tester", "text": text}, time.Second)
		if err != nil || ack["status"] != "queued" || ack["detail"] != "queued in the agent's inbox" {
			t.Fatalf("send %q: %v %v", text, ack, err)
		}
		return ack["delivery_id"].(string)
	}
	stages := func(id string) map[string]string {
		rows, _ := rig.store.StagesFor(ctx, id)
		out := map[string]string{}
		for _, r := range rows {
			note, _ := r.Detail["note"].(string)
			out[r.Stage] = note
		}
		return out
	}
	hang := send("hang")
	acpWait(t, "hang's handoff", func() bool { _, ok := stages(hang)["thread_input_accepted"]; return ok })
	if note := stages(hang)["acp_queued"]; note != "queued in the agent's inbox" {
		t.Fatalf("hang's stages %v", stages(hang))
	}
	late := send("late")
	time.Sleep(700 * time.Millisecond) // past its ttl, still behind hang
	rig.restartDaemon(t)
	rig.adoptAll(t)
	acpWait(t, "the late row to be reported expired", func() bool { _, ok := stages(late)["expired"]; return ok })
	if _, ran := stages(late)["thread_input_accepted"]; ran {
		t.Fatalf("an expired row ran: %v", stages(late))
	}
}

// The open-asks reminder is read when its turn comes, not when it fell due:
// asks answered by the turns between are not raised (#1433 review).
func TestACPReminderIsReadWhenItRuns(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	acpSend(t, p, "hang") // the worker is in a turn; next is the test's
	acpWait(t, "the worker to take hang", func() bool {
		rows, _ := rig.store.ListDeliveries(ctx, string(p.id), 5, time.Time{})
		return len(rows) == 0
	})
	cid, err := rig.asks.Register(ctx, RegisterAskParams{FromPeerName: "alpha", ToPeerID: p.id, Text: "which port?"})
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.reminderDue = true // a turn ended with the ask open
	p.mu.Unlock()
	rig.asks.Close(ctx, cid, "answered") // a later turn answered it
	if turn, ok := p.next(ctx); ok {
		t.Fatalf("a reminder for an answered ask: %q", turn.text)
	}
	cid2, _ := rig.asks.Register(ctx, RegisterAskParams{FromPeerName: "alpha", ToPeerID: p.id, Text: "which branch?"})
	p.mu.Lock()
	p.reminderDue = true
	p.mu.Unlock()
	if turn, ok := p.next(ctx); !ok || !turn.reminder || !strings.Contains(turn.text, "which branch?") {
		t.Fatalf("reminder %+v %v, want the open ask %s", turn, ok, cid2)
	}
}

// queueRow puts a notify row in p's inbox directly, as the transport would.
func (r *acpRig) queueRow(t *testing.T, p *acpPeer, text string) string {
	t.Helper()
	d, err := r.store.AppendDelivery(context.Background(), state.QueuedDelivery{PeerID: string(p.id), Kind: state.DeliveryNotify, FromPeerName: "tester", ToPeerName: "x", Text: text,
		Metadata: map[string]any{queuedFrameKey: map[string]any{"type": "notify", "from_peer": "tester", "text": text}}}, 3600, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return d.DeliveryID
}

// stopWorker ends p's process, so the test is the inbox's only taker.
func stopWorker(t *testing.T, p *acpPeer) {
	t.Helper()
	if err := p.proc.Stop(time.Second); err != nil {
		t.Logf("stop: %v", err)
	}
	<-p.proc.Exited()
}

// A row leaves the inbox only into the agent: a prompt that could not be
// written (the agent's pipe gone) is given back in its place, first in
// line, and the process takes no more, so it never loops on a broken pipe;
// the next process runs it (#1433 review).
func TestACPRowWhosePromptIsNeverWrittenGoesBack(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	stopWorker(t, p)
	rig.queueRow(t, p, "first")
	rig.queueRow(t, p, "second")
	p.takeMu.Lock()
	turn, ok := p.next(ctx)
	if !ok || turn.row == nil || turn.row.Text != "first" {
		p.takeMu.Unlock()
		t.Fatalf("took %+v %v", turn, ok)
	}
	p.turn(turn, p.takeMu.Unlock)
	for _, recorded := range rig.chat.waitFor(t, 0) {
		if strings.Contains(recorded, "first") {
			t.Fatalf("a prompt never written was recorded as a turn: %q", recorded)
		}
	}
	p.takeMu.Lock()
	again, retook := p.next(ctx)
	p.takeMu.Unlock()
	if retook {
		t.Fatalf("a process whose pipe broke took %+v", again)
	}
	next, err := rig.store.ClaimDelivery(ctx, string(p.id), "acp-next", time.Time{})
	if err != nil || next == nil || next.Text != "first" {
		t.Fatalf("the next process took %+v %v, want first, given back", next, err)
	}
	stages, _ := rig.store.StagesFor(ctx, next.DeliveryID)
	for _, st := range stages {
		if st.Stage == "thread_input_accepted" || st.Stage == "dequeued" {
			t.Fatalf("a prompt never written traced as handed over: %+v", stages)
		}
	}
}

// A row whose prompt was written but whose removal never landed (a crash
// or a store error in between) is not prompted again by the next process:
// the plug's delivery ledger knows it, so it is dropped as a repeat, and
// the inbox goes on (#1433 review).
func TestACPRowHandedOverButNeverRemovedIsNotPromptedTwice(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	stopWorker(t, p)
	rig.queueRow(t, p, "once")
	d, err := rig.store.ClaimDelivery(ctx, string(p.id), p.token, time.Time{})
	if err != nil || d == nil {
		t.Fatalf("claim: %+v %v", d, err)
	}
	seen, done, err := rig.plug.delivered.Begin(ctx, d.DeliveryID)
	if seen || err != nil {
		t.Fatalf("begin: %v %v", seen, err)
	}
	done(true) // written; the process ends before the row is removed
	if _, err := rig.plug.Adopt(ctx, ACPAdoption{PeerID: p.id, SessionID: p.session, Spawn: p.spec}); err != nil {
		t.Fatalf("next process: %v", err)
	}
	next := rig.plug.get(p.id)
	rig.queueRow(t, next, "after")
	rig.plug.Wake(p.id)
	acpWait(t, "after to run", func() bool {
		rig.chat.mu.Lock()
		defer rig.chat.mu.Unlock()
		for _, turn := range rig.chat.turns {
			if strings.Contains(turn, "after") {
				return true
			}
		}
		return false
	})
	rig.chat.mu.Lock()
	defer rig.chat.mu.Unlock()
	for _, turn := range rig.chat.turns {
		if strings.Contains(turn, "once") {
			t.Fatalf("a row handed over ran again: %q", rig.chat.turns)
		}
	}
	rig.chat.mu.Unlock()
	// The prompt is recorded before its row is deleted: wait for that.
	acpWait(t, "the inbox to empty", func() bool {
		rows, _ := rig.store.ListDeliveries(ctx, string(p.id), 5, time.Time{})
		return len(rows) == 0
	})
	rig.chat.mu.Lock()
}

// A row claimed by a process that is gone, and never handed over, runs
// first in the next process, ahead of what came after it (#1433 review).
func TestACPStaleClaimRunsFirstInTheNextProcess(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	stopWorker(t, p)
	rig.queueRow(t, p, "claimed-then-lost")
	if d, err := rig.store.ClaimDelivery(ctx, string(p.id), "acp-dead", time.Time{}); err != nil || d == nil {
		t.Fatalf("claim: %+v %v", d, err)
	}
	rig.queueRow(t, p, "behind-it")
	before := len(rig.chat.waitFor(t, 0))
	if _, err := rig.plug.Adopt(ctx, ACPAdoption{PeerID: p.id, SessionID: p.session, Spawn: p.spec}); err != nil {
		t.Fatalf("next process: %v", err)
	}
	turns := rig.chat.waitFor(t, before+4) // two prompts, two replies
	var order []string
	for _, turn := range turns[before:] {
		for _, text := range []string{"claimed-then-lost", "behind-it"} {
			if strings.HasPrefix(turn, "user: ") && strings.Contains(turn, text) {
				order = append(order, text)
			}
		}
	}
	if len(order) != 2 || order[0] != "claimed-then-lost" {
		t.Fatalf("ran %v, want the lost claim first", order)
	}
}

// breakPipe gives p's claimed head back as a failed write does.
func (r *acpRig) breakPipe(t *testing.T, p *acpPeer, text string) {
	t.Helper()
	ctx := context.Background()
	p.takeMu.Lock() // the worker waits; this test takes
	defer p.takeMu.Unlock()
	r.queueRow(t, p, text)
	d, err := r.store.ClaimDelivery(ctx, string(p.id), p.token, time.Time{})
	if err != nil || d == nil {
		t.Fatalf("claim: %+v %v", d, err)
	}
	p.handedOver(ctx, acpTurn{row: d, done: func(bool) {}}, false)
}

func (r *acpRig) brokenTraced(t *testing.T, id string) {
	t.Helper()
	acpWait(t, "the acp_transport_broken trace", func() bool {
		stages, _ := r.store.StagesFor(context.Background(), id)
		for _, st := range stages {
			if st.Stage == "acp_transport_broken" {
				return true
			}
		}
		return false
	})
}

// A prompt pipe that breaks ends the peer as an exit does (binding lost,
// acp_transport_broken), and its rows stay queued, the given-back one
// traced, until they expire: not lost silently, not yet resumed (#1449).
func TestACPBrokenPipeEndsThePeerAndKeepsItsRows(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	rig.breakPipe(t, p, "kept")
	<-p.proc.Exited()
	rows, _ := rig.store.ListDeliveries(context.Background(), string(p.id), 5, time.Time{})
	if len(rows) != 1 || rows[0].Text != "kept" {
		t.Fatalf("inbox %+v", rows)
	}
	rig.brokenTraced(t, rows[0].DeliveryID)
	acpWait(t, "the peer to end", func() bool { return rig.plug.get(p.id) == nil && rig.bindingStatus(t, p.id) == state.BindingLost })
}

// A head the store cannot delete (a repeat, a settled ask) is not retried
// in a loop under takeMu: the worker yields, and a stop still gets the lock
// (#1433 review).
func TestACPInboxYieldsWhenItCannotRemoveItsHead(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	stopWorker(t, p)
	id := rig.queueRow(t, p, "stuck")
	_, done, _ := rig.plug.delivered.Begin(ctx, id)
	done(true) // handed over already: a repeat to remove
	db, err := sql.Open("sqlite", "file:"+rig.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER no_delete BEFORE DELETE ON queued_deliveries BEGIN SELECT RAISE(ABORT, 'no delete'); END`); err != nil {
		t.Fatal(err)
	}
	took := make(chan bool, 1)
	go func() {
		p.takeMu.Lock()
		_, ok := p.next(ctx)
		p.takeMu.Unlock()
		took <- ok
	}()
	select {
	case ok := <-took:
		if ok {
			t.Fatal("took a row it could not remove")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("next spun on a head it could not remove")
	}
}

func TestIsACPPeerOfNoPeer(t *testing.T) {
	if IsACPPeer(nil) {
		t.Fatal("no peer is not an ACP peer")
	}
}

// Taking over the inbox is retried on each wake until it lands: a failure
// leaves the old claim's head held only until the next try (#1433 review).
func TestACPInboxTakeoverIsRetried(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	stopWorker(t, p)
	rig.queueRow(t, p, "held")
	if d, err := rig.store.ClaimDelivery(ctx, string(p.id), "acp-dead", time.Time{}); err != nil || d == nil {
		t.Fatalf("claim: %+v %v", d, err)
	}
	db, err := sql.Open("sqlite", "file:"+rig.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER no_update BEFORE UPDATE ON queued_deliveries BEGIN SELECT RAISE(ABORT, 'no update'); END`); err != nil {
		t.Fatal(err)
	}
	p.takeMu.Lock()
	defer p.takeMu.Unlock()
	p.tookOver = false
	if _, ok := p.next(ctx); ok {
		t.Fatal("took a row while the takeover failed")
	}
	if _, err := db.Exec(`DROP TRIGGER no_update`); err != nil {
		t.Fatal(err)
	}
	turn, ok := p.next(ctx)
	if !ok || turn.row == nil || turn.row.Text != "held" {
		t.Fatalf("after the retry took %+v %v, want held", turn, ok)
	}
	turn.done(false)
}

// A process that ends while its prompt is being written is judged after
// the write resolves: a broken pipe, traced on its row as one, never read
// as a plain exit (#1433 review).
func TestACPExitDuringAPromptWriteIsABrokenPipe(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	p.takeMu.Lock() // a write in flight
	rig.queueRow(t, p, "mid-write")
	d, err := rig.store.ClaimDelivery(ctx, string(p.id), p.token, time.Time{})
	if err != nil || d == nil {
		t.Fatalf("claim: %+v %v", d, err)
	}
	if err := p.proc.Stop(time.Second); err != nil {
		t.Fatal(err)
	}
	<-p.proc.Exited()
	time.Sleep(50 * time.Millisecond) // watch has seen the exit
	p.handedOver(ctx, acpTurn{row: d, done: func(bool) {}}, false)
	p.takeMu.Unlock()
	rig.brokenTraced(t, d.DeliveryID)
}

// A turn's updates wait until its prompt is recorded, so the history
// never shows an answer before its request; and they wait without holding
// up the reader, which must keep reading while a large prompt is written
// (#1433 review).
func TestACPUpdatesWaitForTheirPromptWithoutBlockingTheReader(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	stopWorker(t, p)
	p.mu.Lock()
	p.awaiting = true
	p.text.Reset()
	p.mu.Unlock()
	done := make(chan struct{})
	go func() {
		p.update(acp.Update{Kind: "agent_message_chunk", Text: "early"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reader blocked on a prompt not yet recorded")
	}
	p.mu.Lock()
	if p.text.Len() != 0 || len(p.early) != 1 {
		p.mu.Unlock()
		t.Fatalf("an update applied before its prompt was recorded: text %q early %d", p.text.String(), len(p.early))
	}
	p.mu.Unlock()
	p.promptRecorded()
	p.update(acp.Update{Kind: "agent_message_chunk", Text: " then"})
	p.mu.Lock()
	defer p.mu.Unlock()
	if got := p.text.String(); got != "early then" {
		t.Fatalf("turn text %q, want the held update applied first, in order", got)
	}
}

func (a *ACPPeers) held(id proto.PeerID) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy[id] != nil
}

// Two takebacks of one session at once: exactly one runs, the other is
// busy; and a start that fails releases the reservation (#1433 review).
func TestACPTakebacksAreOneAtATime(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	ad := ACPAdoption{PeerID: p.id, SessionID: p.session, Spawn: p.spec}
	stopWorker(t, p)
	rig.plug.forget(p) // offline here, binding active, as after a failed recovery
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = rig.plug.Adopt(ctx, ad)
		}(i)
	}
	wg.Wait()
	ran, busy := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ran++
		case errors.Is(err, ErrACPBusy):
			busy++
		default:
			t.Fatalf("takeback: %v", err)
		}
	}
	if ran != 1 || busy != 1 {
		t.Fatalf("ran %d busy %d, want exactly one of each", ran, busy)
	}
	if rig.plug.held(p.id) {
		t.Fatal("the reservation outlived its start")
	}
	// A start that fails releases it too.
	bad := ad
	bad.Spawn.Command = filepath.Join(t.TempDir(), "no-such-agent")
	if _, err := rig.plug.Restart(ctx, p.id); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if _, err := rig.plug.Adopt(ctx, bad); err == nil {
		t.Fatal("a start of a missing agent succeeded")
	}
	if rig.plug.held(p.id) {
		t.Fatal("a failed start leaked its reservation")
	}
}

// The plug never publishes a second live process for a peer, even past
// the reservation (#1433 review).
func TestACPPublishRefusesToReplaceALiveProcess(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ad := ACPAdoption{PeerID: p.id, SessionID: p.session, Spawn: p.spec}
	if _, err := rig.plug.start(context.Background(), ad.Spawn, &ad); err == nil {
		t.Fatal("a second process was published over a live one")
	}
	if rig.plug.get(p.id) != p || p.exited() {
		t.Fatal("the live process was replaced")
	}
}

// A kill does not wait on a prompt write blocked on a full pipe: it ends
// within a bound, and the row whose write it broke stays queued (#1433
// review).
func TestACPKillIsNotHeldByABlockedPromptWrite(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	rig.queueRow(t, p, "deaf")
	rig.plug.Wake(p.id)
	acpWait(t, "the agent to stop reading", func() bool {
		rows, _ := rig.store.ListDeliveries(ctx, string(p.id), 5, time.Time{})
		return len(rows) == 0
	})
	rig.queueRow(t, p, strings.Repeat("x", 1<<20)) // larger than any pipe buffer
	rig.plug.Wake(p.id)
	acpWait(t, "the big write to block", func() bool {
		if !p.takeMu.TryLock() {
			return true
		}
		p.takeMu.Unlock()
		return false
	})
	stopped := make(chan error, 1)
	go func() { stopped <- p.stop(ctx) }()
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		t.Fatal("the kill hung behind a blocked prompt write")
	}
	rows, _ := rig.store.ListDeliveries(ctx, string(p.id), 5, time.Time{})
	if len(rows) != 1 || len(rows[0].Text) != 1<<20 {
		t.Fatalf("inbox after the kill: %d rows, want the blocked one kept", len(rows))
	}
	if claim := rows[0].Metadata["claim"]; claim != nil {
		t.Fatalf("the blocked row is still claimed (%v) after the kill returned, want it given back", claim)
	}
}

// A takeback that read the binding before another brought the peer back
// is busy, and leaves the live binding active (#1433 review).
func TestAStaleTakebackOfALivePeerIsBusy(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	_, err := rig.plug.Adopt(context.Background(), ACPAdoption{PeerID: p.id, SessionID: p.session, Spawn: p.spec})
	if !errors.Is(err, ErrACPBusy) {
		t.Fatalf("stale takeback: %v, want busy", err)
	}
	if st := rig.bindingStatus(t, p.id); st != state.BindingActive {
		t.Fatalf("binding %s, want the live one active", st)
	}
	if rig.plug.get(p.id) != p || p.exited() {
		t.Fatal("the live process was disturbed")
	}
}

// A stop waits for a handoff in flight before it closes the session, so
// session/close never overtakes a claimed prompt (#1433 review).
func TestACPStopLetsAHandoffInFlightFinishFirst(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	p.takeMu.Lock() // a row claimed, its prompt about to be written
	stopped := make(chan error, 1)
	go func() { stopped <- p.stop(context.Background()) }()
	time.Sleep(acpHandoffWait / 2)
	if p.exited() {
		t.Fatal("the stop closed the agent under a handoff in flight")
	}
	p.takeMu.Unlock() // the handoff settles
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		t.Fatal("the stop never finished")
	}
	if !p.exited() {
		t.Fatal("the stop left the agent running")
	}
}

// A process that ends before its start releases the peer's reservation is
// still settled once it does: offline, binding lost, never forgotten
// quietly (#1433 review).
func TestAnExitBeforeItsStartReleasesIsStillSettled(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	release, err := rig.plug.reserve(p.id) // its start not yet released
	if err != nil {
		t.Fatal(err)
	}
	if err := p.proc.Stop(time.Second); err != nil { // ends on its own
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if st := rig.bindingStatus(t, p.id); st != state.BindingActive || rig.plug.get(p.id) != p {
		t.Fatalf("settled under its start's reservation: binding %s", st)
	}
	release()
	acpWait(t, "the exit to be settled", func() bool { return rig.plug.get(p.id) == nil && rig.bindingStatus(t, p.id) == state.BindingLost })
}

// A send refused at a full inbox still wakes its worker, so one stalled
// on a passing store error resumes on the next request, no poll (#1433
// review).
func TestAFullInboxWakesItsStalledWorker(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	rig.plug.WithQueueConfig(0, 1)
	time.Sleep(200 * time.Millisecond) // the worker sleeps on an empty inbox
	rig.queueRow(t, p, "stalled")      // a row it missed: no wake
	_, err := rig.plug.Transport().SendAndWaitDeliveryAck(context.Background(), p.id, map[string]any{"type": "notify", "text": "one more"}, time.Second)
	if !IsInboxFull(err) {
		t.Fatalf("send at the cap: %v", err)
	}
	acpWait(t, "the stalled row to run", func() bool {
		rig.chat.mu.Lock()
		defer rig.chat.mu.Unlock()
		for _, turn := range rig.chat.turns {
			if strings.Contains(turn, "stalled") {
				return true
			}
		}
		return false
	})
}

// An old process whose exit is settled after a takeback replaced it leaves
// the replacement alone: its binding stays active and it stays on the
// plug (#1433 review).
func TestAnOldExitLeavesItsReplacementAlone(t *testing.T) {
	rig := newACPRig(t)
	_, p := rig.mustSpawn(t)
	ctx := context.Background()
	release, err := rig.plug.reserve(p.id) // a takeback under way
	if err != nil {
		t.Fatal(err)
	}
	if err := p.proc.Stop(time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.plug.adoptHeld(ctx, ACPAdoption{PeerID: p.id, SessionID: p.session, Spawn: p.spec}); err != nil {
		release()
		t.Fatalf("takeback: %v", err)
	}
	next := rig.plug.get(p.id)
	release() // the old watcher settles now
	time.Sleep(300 * time.Millisecond)
	if rig.plug.get(p.id) != next || next == p {
		t.Fatal("the old exit took the replacement off the plug")
	}
	if st := rig.bindingStatus(t, p.id); st != state.BindingActive {
		t.Fatalf("binding %s, want the replacement's active", st)
	}
}

// An adopt claims its conversation (#1197): a second adopt of it is refused
// until the first ends; an active binding's conversation is its peer's (the
// daemon takes it back at start); a lost or killed one's is free.
func TestAnAdoptClaimsItsConversation(t *testing.T) {
	ctx := context.Background()
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	observe := func(peer, session string, status state.BindingStatus) {
		path, source := "/w", ACPSourceURI(session)
		if _, err := store.UpsertObservation(ctx, state.Observation{PeerID: &peer, Backend: "antigravity", ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
			Status: status, Metadata: lostMeta(status)}); err != nil {
			t.Fatal(err)
		}
	}
	observe("p-run", "running", state.BindingActive)
	observe("p-lost", "lost", state.BindingLost)
	observe("p-kill", "killed", state.BindingArchived)
	a := NewACPPeers(nil, store, nil, nil, nil, "/usr/bin/true")
	first, err := a.claimSession(ctx, proto.AgentAntigravity, "outside", "", "/w")
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	var owned *ACPSessionOwnedError
	if _, err := a.claimSession(ctx, proto.AgentAntigravity, "outside", "", "/w"); !errors.As(err, &owned) || owned.Peer != "" {
		t.Fatalf("a second adopt while the first runs: %v", err)
	}
	first.release()
	if again, err := a.claimSession(ctx, proto.AgentAntigravity, "outside", "", "/w"); err != nil {
		t.Fatalf("after the first ended: %v", err)
	} else {
		again.release()
	}
	if _, err := a.claimSession(ctx, proto.AgentAntigravity, "running", "", "/w"); !errors.As(err, &owned) || owned.Peer != "p-run" {
		t.Fatalf("an active binding's conversation: %v", err)
	}
	// A conversation a live peer of the plug runs is its own, even when its
	// binding row was never written (the write failed or was cut short).
	a.peers["p-live"] = &acpPeer{backend: proto.AgentAntigravity, session: "live-unbound"}
	if _, err := a.claimSession(ctx, proto.AgentAntigravity, "live-unbound", "", "/w"); !errors.As(err, &owned) || owned.Peer != "p-live" {
		t.Fatalf("a live peer's conversation: %v", err)
	}
	delete(a.peers, "p-live")
	if c, err := a.claimSession(ctx, proto.AgentAntigravity, "killed", "", "/elsewhere"); err != nil || c.lost != "" {
		t.Fatalf("a closed peer's conversation: %+v %v, want a new peer", c, err)
	} else {
		c.release()
	}
	// A lost peer's conversation takes the peer back, held from the claim
	// on, so a close of it meanwhile is busy (#1197 review).
	lost, err := a.claimSession(ctx, proto.AgentAntigravity, "lost", "", "/w")
	if err != nil || lost.lost != "p-lost" || lost.path != "/w" {
		t.Fatalf("a lost peer's conversation: %+v %v", lost, err)
	}
	if _, err := a.Hold("p-lost"); !errors.Is(err, ErrACPBusy) {
		t.Fatalf("a close during the re-adopt: %v, want busy", err)
	}
	lost.release()
	if hold, err := a.Hold("p-lost"); err != nil {
		t.Fatalf("the claim kept its lost peer: %v", err)
	} else {
		hold()
	}
	// From another directory the lost peer could not come back under its
	// id, and a new one would strand its inbox (#1197 review).
	var moved *ACPSessionPathError
	if _, err := a.claimSession(ctx, proto.AgentAntigravity, "lost", "", "/moved"); !errors.As(err, &moved) || moved.Peer != "p-lost" || moved.Path != "/w" {
		t.Fatalf("a lost peer's conversation from another directory: %v", err)
	}
	if c, err := a.claimSession(ctx, proto.AgentAntigravity, "lost", "", "/w"); err != nil {
		t.Fatalf("a refused claim kept the conversation: %v", err)
	} else {
		c.release()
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
	_ = a.bindActive(ctx, p.id, p.spec, p.session)
	a.Retire(ctx, p.id) // the close, before the exit is written
	a.markLost(ctx, p.id, p.spec, p.session, "acp_exited")
	if b, _ := store.GetByRuntimeSession(ctx, "s-race", nil, nil); b == nil || b.Status != state.BindingArchived {
		t.Fatalf("binding after the exit = %+v, want archived", b)
	}
	// A late exit of a closed peer whose conversation was adopted again (a
	// new peer's active binding) leaves the new peer's binding alone.
	newer := &acpPeer{plug: a, id: "repow-dev-newer", spec: p.spec, session: "s-race"}
	_ = a.bindActive(ctx, newer.id, newer.spec, newer.session)
	a.markLost(ctx, p.id, p.spec, p.session, "acp_exited")
	if b, _ := store.GetByRuntimeSession(ctx, "s-race", nil, nil); b == nil || b.Status != state.BindingActive || *b.PeerID != string(newer.id) {
		t.Fatalf("binding after the old peer's late exit = %+v, want the new peer's, active", b)
	}
	// Without a close, an exit is lost.
	q := &acpPeer{plug: a, id: "repow-dev-exited", spec: p.spec, session: "s-exit"}
	_ = a.bindActive(ctx, q.id, q.spec, q.session)
	a.markLost(ctx, q.id, q.spec, q.session, "acp_exited")
	if b, _ := store.GetByRuntimeSession(ctx, "s-exit", nil, nil); b == nil || b.Status != state.BindingLost {
		t.Fatalf("binding after a plain exit = %+v, want lost", b)
	}
}

// An operator close never races a starting spawn: the start holds the new
// peer's reservation from registration to publish, so a close meanwhile is
// busy; one that finished before the start held it stands; and a peer
// published before the close is stopped and archived by it (#1197).
func TestAnOperatorCloseNeverRacesAStartingSpawn(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	spawned, ap := r.mustSpawn(t)
	release, err := r.plug.Hold(spawned.PeerID)
	if err != nil {
		t.Fatal(err)
	}
	r.plug.Retire(ctx, spawned.PeerID) // the close, after the publish
	release()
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

	// A close while the next spawn starts is busy.
	var starting proto.PeerID
	r.plug.whileStarting = func(_ context.Context, id proto.PeerID) {
		starting = id
		if _, err := r.plug.Hold(id); !errors.Is(err, ErrACPBusy) {
			t.Errorf("a close during the start: %v, want busy", err)
		}
	}
	next, err := r.spawn(t, r.dir)
	if err != nil || next.PeerID != starting {
		t.Fatalf("spawn = %v %v, want %s published", next, err, starting)
	}

	// A close that finished before the start held the peer stands.
	r.plug.whileStarting = func(ctx context.Context, id proto.PeerID) {
		starting = id
		if err := r.store.Retire(ctx, id, time.Now(), true); err != nil {
			t.Error(err)
		}
	}
	if _, err := r.spawn(t, r.dir); err == nil || !strings.Contains(err.Error(), "closed while it was starting") {
		t.Fatalf("a spawn closed before it held its peer: %v", err)
	}
	r.plug.whileStarting = nil
	if r.plug.get(starting) != nil {
		t.Fatalf("%s was published after its close", starting)
	}
	if release, err := r.plug.Hold(starting); err != nil {
		t.Fatalf("the failed start kept its reservation: %v", err)
	} else {
		release()
	}
}

// A start that hangs while it holds its peer is bounded: past acpStartWithin
// it fails and releases the reservation, so a close waiting on busy goes
// through (#1197).
func TestAHungStartReleasesItsPeerAtItsBound(t *testing.T) {
	r := newACPRig(t)
	was := acpStartWithin
	acpStartWithin = 2 * time.Second
	t.Cleanup(func() { acpStartWithin = was })
	held := make(chan proto.PeerID, 1)
	r.plug.whileStarting = func(ctx context.Context, id proto.PeerID) {
		held <- id
		<-ctx.Done() // a store call stuck until the start's bound
	}
	done := make(chan error, 1)
	go func() { _, err := r.spawn(t, r.dir); done <- err }()
	id := <-held
	if _, err := r.plug.Hold(id); !errors.Is(err, ErrACPBusy) {
		t.Fatalf("a close during the hung start: %v, want busy", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a start that hung past its bound was published")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a hung start was never bounded")
	}
	release, err := r.plug.Hold(id)
	if err != nil {
		t.Fatalf("the close after the bound: %v", err)
	}
	release()
	if r.plug.get(id) != nil {
		t.Fatal("the hung start's peer is running")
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

// A stop that finishes after the conversation was taken over by another
// peer leaves that peer's binding alone (#1298 review).
func TestALateStopNeverArchivesAReplacementsBinding(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	spawned, ap := r.mustSpawn(t)
	_ = r.plug.bindActive(ctx, "p-new", ap.spec, ap.session) // the re-adopt
	if err := r.plug.StopPeer(ctx, &proto.Peer{PeerID: spawned.PeerID}); err != nil {
		t.Logf("stop: %v", err)
	}
	if got := r.bindingStatus(t, "p-new"); got != state.BindingActive {
		t.Fatalf("the replacement's binding = %s, want active", got)
	}
}

// A close that read its bindings before a re-adopt took the conversation
// over leaves the replacement's binding active: the archive is conditional
// on the closed peer still owning it (#1197 review).
func TestAStaleCloseNeverArchivesAReplacementsBinding(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	spawned, ap := r.mustSpawn(t)
	stale, err := r.store.ListBindingsByPeer(ctx, string(spawned.PeerID))
	if err != nil || len(stale) == 0 {
		t.Fatalf("bindings: %v %v", stale, err)
	}
	_ = r.plug.bindActive(ctx, "p-new", ap.spec, ap.session) // the re-adopt
	r.plug.archiveClosed(ctx, spawned.PeerID, stale)
	if got := r.bindingStatus(t, "p-new"); got != state.BindingActive {
		t.Fatalf("the replacement's binding = %s, want active", got)
	}
}

// A start that cannot record its active binding fails, and nothing runs: a
// peer without one would not come back after a daemon restart (#1197 review).
func TestAStartThatCannotBindFails(t *testing.T) {
	r := newACPRig(t)
	db, err := sql.Open("sqlite", "file:"+r.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, trigger := range []string{"INSERT", "UPDATE"} {
		if _, err := db.Exec(`CREATE TRIGGER no_binding_` + trigger + ` BEFORE ` + trigger + ` ON session_bindings BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
			t.Fatal(err)
		}
	}
	_, err = r.spawn(t, r.dir)
	if err == nil || !strings.Contains(err.Error(), "session binding") {
		t.Fatalf("spawn = %v, want a binding failure", err)
	}
	r.plug.mu.Lock()
	running := len(r.plug.peers)
	r.plug.mu.Unlock()
	if running != 0 {
		t.Fatalf("%d peers run without a binding", running)
	}
}

// A start the shutdown refuses writes no binding, so the next daemon brings
// nothing back; and re-adopting a lost conversation as the shutdown lands
// leaves its lost binding as it was, its peer's to come back to (#1197
// review). A start past its shutdown check publishes first (Close waits).
func TestAStartTheShutdownRefusedLeavesTheBindingsAlone(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	session, lost := "s-lost", "p-lost"
	t.Setenv(acptest.SessionsEnv, session+"="+r.dir)
	path, source := r.dir, ACPSourceURI(session)
	if _, err := r.store.UpsertObservation(ctx, state.Observation{
		PeerID: &lost, Backend: string(proto.AgentAntigravity), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Status: state.BindingLost, Metadata: map[string]any{"container": ACPInProcess, "circle": "dev", "ended": "acp_exited"},
	}); err != nil {
		t.Fatal(err)
	}
	r.reg.mu.Lock()
	r.reg.peers[proto.PeerID(lost)] = &proto.Peer{PeerID: proto.PeerID(lost), Backend: proto.AgentAntigravity, Circle: "dev", Path: r.dir}
	r.reg.mu.Unlock()
	var refused []proto.PeerID
	r.plug.whileStarting = func(_ context.Context, id proto.PeerID) {
		refused = append(refused, id)
		r.plug.Close(ctx)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.plug.Spawn(ctx, ACPSpawn{
		Backend: proto.AgentAntigravity, Command: ShellQuote(exe), Path: r.dir, Circle: "dev", Role: proto.RoleAgent,
		Env: map[string]string{acptest.Env: "plain"}, SessionID: session,
	}); !errors.Is(err, ErrACPStopping) {
		t.Fatalf("re-adopt during shutdown = %v, want stopping", err)
	}
	b, err := r.store.GetByRuntimeSession(ctx, session, nil, nil)
	if err != nil || b == nil || b.Status != state.BindingLost || *b.PeerID != lost {
		t.Fatalf("the lost binding after a refused re-adopt = %+v %v, want %s's, lost", b, err, lost)
	}
	r.restartDaemon(t)
	r.plug.whileStarting = func(_ context.Context, id proto.PeerID) {
		refused = append(refused, id)
		r.plug.Close(ctx)
	}
	if _, err := r.spawn(t, t.TempDir()); !errors.Is(err, ErrACPStopping) {
		t.Fatalf("spawn during shutdown = %v, want stopping", err)
	}
	for _, id := range refused {
		if id == proto.PeerID(lost) {
			continue
		}
		if bindings, _ := r.store.ListBindingsByPeer(ctx, string(id)); len(bindings) != 0 {
			t.Fatalf("a refused start left bindings: %+v", bindings[0])
		}
	}
	r.restartDaemon(t)
	if adoptable, err := r.plug.Adoptable(ctx, ""); err != nil || len(adoptable) != 0 {
		t.Fatalf("adoptable after the restart = %v %v, want none", adoptable, err)
	}
}

// A lost peer's conversation re-adopted by --session is that peer back, by
// its id: a registry that will not give the id back (its recorded pid was
// recycled by a live process) fails the adopt loud, with the lost binding
// and the peer's queued mail left as they were, never a new id that would
// strand the inbox; once the id is free the same peer resumes its inbox
// (#1197 review).
func TestALostPeerReAdoptIsThatPeerOrNothing(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	spawned, ap := r.mustSpawn(t)
	session := ap.session
	t.Setenv(acptest.SessionsEnv, session+"="+r.dir)
	ap.proc.Stop(time.Second) // agy exits on its own: the peer is lost
	acpWait(t, "the peer to be lost", func() bool {
		b, _ := r.store.GetByRuntimeSession(ctx, session, nil, nil)
		return b != nil && b.Status == state.BindingLost && r.plug.get(spawned.PeerID) == nil
	})
	acpWait(t, "the exit to settle", func() bool {
		release, err := r.plug.Hold(spawned.PeerID)
		if err != nil {
			return false
		}
		release()
		return true
	})
	row := r.queueRow(t, &acpPeer{id: spawned.PeerID}, "while you were away")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	readopt := func() (ACPSpawned, error) {
		return r.plug.Spawn(ctx, ACPSpawn{
			Backend: proto.AgentAntigravity, Command: ShellQuote(exe), Path: r.dir, Circle: "dev", Role: proto.RoleAgent,
			Env: map[string]string{acptest.Env: "plain"}, SessionID: session,
		})
	}
	r.reg.mu.Lock()
	r.reg.refuseClaims = true
	r.reg.mu.Unlock()
	if got, err := readopt(); err == nil || !strings.Contains(err.Error(), "not "+string(spawned.PeerID)) {
		t.Fatalf("re-adopt the registry would not give the id back = %+v %v, want a loud failure", got, err)
	}
	b, _ := r.store.GetByRuntimeSession(ctx, session, nil, nil)
	if b == nil || *b.PeerID != string(spawned.PeerID) || b.Status != state.BindingLost {
		t.Fatalf("binding after the failed re-adopt = %+v, want %s's, lost", b, spawned.PeerID)
	}
	if left, _ := r.store.ListDeliveries(ctx, string(spawned.PeerID), 10, time.Time{}); len(left) != 1 || left[0].DeliveryID != row {
		t.Fatalf("the lost peer's inbox after the failed re-adopt = %v, want its row", left)
	}
	r.reg.mu.Lock()
	r.reg.refuseClaims = false
	r.reg.mu.Unlock()
	back, err := readopt()
	if err != nil || back.PeerID != spawned.PeerID {
		t.Fatalf("re-adopt = %+v %v, want %s back", back, err, spawned.PeerID)
	}
	acpWait(t, "the same peer to take its queued mail", func() bool {
		left, _ := r.store.ListDeliveries(ctx, string(spawned.PeerID), 10, time.Time{})
		return len(left) == 0
	})
}

// A re-adopt of a lost peer that cannot record its binding fails, and the
// peer only goes offline: a terminal close would fail its jobs for good,
// though a retry brings the same peer back (#1197 review).
func TestAFailedReAdoptKeepsItsPeerRecoverable(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	spawned, ap := r.mustSpawn(t)
	session := ap.session
	t.Setenv(acptest.SessionsEnv, session+"="+r.dir)
	ap.proc.Stop(time.Second)
	acpWait(t, "the peer to be lost", func() bool {
		b, _ := r.store.GetByRuntimeSession(ctx, session, nil, nil)
		if b == nil || b.Status != state.BindingLost {
			return false
		}
		release, err := r.plug.Hold(spawned.PeerID)
		if err != nil {
			return false
		}
		release()
		return true
	})
	db, err := sql.Open("sqlite", "file:"+r.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER no_active BEFORE INSERT ON session_bindings WHEN NEW.status = 'active' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.plug.Spawn(ctx, ACPSpawn{
		Backend: proto.AgentAntigravity, Command: ShellQuote(exe), Path: r.dir, Circle: "dev", Role: proto.RoleAgent,
		Env: map[string]string{acptest.Env: "plain"}, SessionID: session,
	}); err == nil || !strings.Contains(err.Error(), "session binding") {
		t.Fatalf("re-adopt with no binding = %v, want a binding failure", err)
	}
	_, offline := r.reg.seen()
	if !strings.Contains(offline, string(spawned.PeerID)+":false:acp_spawn_failed") || strings.Contains(offline, string(spawned.PeerID)+":true:acp_spawn_failed") {
		t.Fatalf("offline = %s, want %s non-terminal", offline, spawned.PeerID)
	}
}

// A start blocked writing to an agent that stopped reading stdin still ends
// at its bound: the process is stopped, which fails the write, and the
// conversation's claim is released (#1197 review).
func TestAStartBlockedOnADeafAgentEndsAtItsBound(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	was := acpStartWithin
	acpStartWithin = 2 * time.Second
	t.Cleanup(func() { acpStartWithin = was })
	t.Setenv(acptest.SessionsEnv, "s-a="+r.dir+";s-b="+r.dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.plug.Spawn(ctx, ACPSpawn{
			Backend: proto.AgentAntigravity, Command: ShellQuote(exe), Path: r.dir, Circle: "dev", Role: proto.RoleAgent,
			Env: map[string]string{acptest.Env: "plain", acptest.ListDeafEnv: "1"}, SessionID: "s-b",
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("an adopt blocked on a deaf agent succeeded")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("an adopt blocked on a deaf agent's pipe was never bounded")
	}
	claim, err := r.plug.claimSession(ctx, proto.AgentAntigravity, "s-b", "dev", r.dir)
	if err != nil {
		t.Fatalf("the bounded adopt kept its claim: %v", err)
	}
	claim.release()
}

// The retention sweep never deletes a transcript a peer holds open, as a
// re-adopt does before its binding is active again; once it is closed, the
// sweep's clock applies (#1197 review).
func TestTheSweepSparesAnOpenTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	tr := openACPTranscript("s-reopened")
	if tr == nil {
		t.Fatal("no transcript")
	}
	file := filepath.Join(ACPTranscriptDir(), ACPTranscriptName("s-reopened"))
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	week := state.RetentionPolicy{Content: 7 * 24 * time.Hour}
	if got := ExpireACPTranscripts(store)(ctx, week, time.Now()); got["acp_transcripts.delete"] != 0 {
		t.Fatalf("the sweep deleted an open transcript: %v", got)
	}
	tr.close()
	if got := ExpireACPTranscripts(store)(ctx, week, time.Now()); got["acp_transcripts.delete"] != 1 {
		t.Fatalf("a closed old transcript was kept: %v", got)
	}
}

// A lost peer re-adopted by --session comes back in its own role, as its
// binding recorded it, whatever role the request names: an orchestrator
// stays one (#1197 review).
func TestALostPeerComesBackInItsRole(t *testing.T) {
	r := newACPRig(t)
	ctx := context.Background()
	session, lost := "s-boss", "p-boss"
	t.Setenv(acptest.SessionsEnv, session+"="+r.dir)
	path, source := r.dir, ACPSourceURI(session)
	if _, err := r.store.UpsertObservation(ctx, state.Observation{
		PeerID: &lost, Backend: string(proto.AgentAntigravity), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Status: state.BindingLost, Metadata: map[string]any{"container": ACPInProcess, "circle": "dev", "role": string(proto.RoleOrchestrator), "ended": "acp_exited", acpLostByKey: acpLostByPlug},
	}); err != nil {
		t.Fatal(err)
	}
	r.reg.mu.Lock()
	r.reg.peers[proto.PeerID(lost)] = &proto.Peer{PeerID: proto.PeerID(lost), Backend: proto.AgentAntigravity, Circle: "dev", Path: r.dir, Role: proto.RoleOrchestrator}
	r.reg.mu.Unlock()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	back, err := r.plug.Spawn(ctx, ACPSpawn{
		Backend: proto.AgentAntigravity, Command: ShellQuote(exe), Path: r.dir, Circle: "dev", Role: proto.RoleAgent,
		Env: map[string]string{acptest.Env: "plain"}, SessionID: session,
	})
	if err != nil || back.PeerID != proto.PeerID(lost) {
		t.Fatalf("re-adopt = %+v %v", back, err)
	}
	if p, _ := r.reg.GetPeer(proto.PeerID(lost)); p.Role != proto.RoleOrchestrator {
		t.Fatalf("registered role = %s, want orchestrator", p.Role)
	}
	if b, _ := r.store.GetByRuntimeSession(ctx, session, nil, nil); b.Metadata["role"] != string(proto.RoleOrchestrator) {
		t.Fatalf("binding role = %v, want orchestrator", b.Metadata["role"])
	}
}

// reAdoptDuringRead runs a lost conversation's re-adopt and restart-stop
// (open its transcript, bind it active, close it) while the sweep reads the
// bindings, and answers with what the store held before that sequence.
type reAdoptDuringRead struct {
	store   *state.Store
	readopt func()
}

func (r reAdoptDuringRead) ActiveBindingsOf(ctx context.Context, container string) ([]*state.SessionBinding, error) {
	before, err := r.store.ActiveBindingsOf(ctx, container)
	done := make(chan struct{})
	go func() { r.readopt(); close(done) }()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond): // blocked: the sweep holds the transcript lock
	}
	return before, err
}

// A lost conversation re-adopted and stopped for a restart between the
// sweep's read of the bindings and its deletions keeps its transcript: the
// read and the deletions are one step under the transcript lock (#1197
// review).
func TestTheSweepKeepsATranscriptReAdoptedWhileItReads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	session, peerID, path := "s-back", "p-back", "/w"
	source := ACPSourceURI(session)
	bind := func(status state.BindingStatus) {
		if _, err := store.UpsertObservation(ctx, state.Observation{PeerID: &peerID, Backend: "antigravity", ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
			Status: status, Metadata: map[string]any{"container": ACPInProcess}}); err != nil {
			t.Error(err)
		}
	}
	bind(state.BindingLost)
	tr := openACPTranscript(session)
	tr.write(map[string]any{"kind": "history"})
	tr.close()
	file := filepath.Join(ACPTranscriptDir(), ACPTranscriptName(session))
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	readopted := make(chan struct{})
	sweep := reAdoptDuringRead{store: store, readopt: func() {
		defer close(readopted)
		back := openACPTranscript(session) // re-adopt
		bind(state.BindingActive)
		back.close() // stopped for a restart
	}}
	ExpireACPTranscripts(sweep)(ctx, state.RetentionPolicy{Content: 7 * 24 * time.Hour}, time.Now())
	<-readopted
	if b, _ := store.GetByRuntimeSession(ctx, session, nil, nil); b == nil || b.Status != state.BindingActive {
		t.Fatalf("binding = %+v, want active", b)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("an active conversation's transcript is gone: %v", err)
	}
}

// lostMeta is a test binding's metadata; a lost one carries the plug's
// mark, as markLost writes it.
func lostMeta(status state.BindingStatus) map[string]any {
	m := map[string]any{"container": ACPInProcess}
	if status == state.BindingLost {
		m[acpLostByKey] = acpLostByPlug
	}
	return m
}

// A spawn and a --session adopt racing on a conversation agy lists before
// the spawn publishes give exactly one peer: the spawn claims the
// conversation it created, and the adopt is refused (#1197 review).
func TestASpawnAndAnAdoptRacingOnANewSessionGiveOnePeer(t *testing.T) {
	r := newACPRig(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var adoptErr error
	adopted := false
	r.plug.whileStarting = func(ctx context.Context, id proto.PeerID) {
		r.reg.mu.Lock()
		session, _ := r.reg.peers[id].Metadata["runtime_session_id"].(string)
		r.reg.mu.Unlock()
		r.plug.whileStarting = nil
		t.Setenv(acptest.SessionsEnv, session+"="+r.dir) // agy lists it already
		_, adoptErr = r.plug.Spawn(ctx, ACPSpawn{
			Backend: proto.AgentAntigravity, Command: ShellQuote(exe), Path: r.dir, Circle: "dev", Role: proto.RoleAgent,
			Env: map[string]string{acptest.Env: "plain"}, SessionID: session,
		})
		adopted = adoptErr == nil
	}
	spawned, err := r.spawn(t, r.dir)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var owned *ACPSessionOwnedError
	if adopted || !errors.As(adoptErr, &owned) {
		t.Fatalf("the racing adopt = %v, want refused as owned", adoptErr)
	}
	n := 0
	for _, p := range r.plug.peers {
		if p.session == spawned.SessionID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d peers run %s, want one", n, spawned.SessionID)
	}
}
