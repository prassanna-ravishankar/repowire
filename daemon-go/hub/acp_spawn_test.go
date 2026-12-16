package hub

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/repowire/repowire/daemon-go/config"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/acptest"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

type acpStack struct {
	h     *Hub
	reg   *peer.Registry
	store *state.Store
	db    string // the store's file
	plug  *service.ACPPeers
	root  string
	exe   string
	// commands is the spawn service's daemon.spawn.commands; a test edits
	// it between steps as a user edits the config.
	commands map[proto.AgentType]string
}

// newACPStack wires an ACP-capable daemon as main does: delivery on the
// hub's routed transport, the plug on spawn and delivery, and an antigravity
// spawn command that starts this test binary as the fake agent.
func newACPStack(t *testing.T) *acpStack {
	t.Helper()
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	store := statetest.NewStore(t, filepath.Join(dir, "state.db"))
	transport := service.NewWebSocketTransport()
	// As main: the registry persists to the daemon's store, which is also its
	// runtime-session index, so a runtime session keeps its peer.
	reg, err := peer.NewRegistry(context.Background(), store, deadLive{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	reg.WithSessionIndex(store)
	h := NewHubWithTransport(reg, transport, "")
	h.store = store // as WithReadDeps threads it in main
	asks := service.NewAskTracker(0)
	messages := service.NewMessages(store) // as main: deliveries carry a message_id
	delivery := service.NewPeerDelivery(reg, h.Router(), h.DeliveryTransport(), asks, store).WithMessages(messages)
	h.WithMessaging(delivery, store).WithAskLifecycle(asks, delivery, reg)
	h.WithMessages(messages)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	commands := map[proto.AgentType]string{proto.AgentAntigravity: service.ShellQuote(exe)}
	svc := service.NewSpawnService(&fakeTmux{}, service.NewFileOwnership("test-host", (&fakeTmux{}).Probe),
		commands, []string{root}).
		WithRuntimeConfig(map[proto.AgentType]map[string][]string{proto.AgentAntigravity: {"fast": {"--fast"}}}, map[string]string{acptest.Env: "plain"})
	h.WithSpawn(svc, reg, asks, "test-host", proto.CircleBoundarySession)
	plug := service.NewACPPeers(reg, store, asks, h.BlockingQuestions(), h.RecordChatTurn, "/usr/bin/true")
	h.WithACPPeers(plug)
	// After the store's TempDir, so HOME's removal runs first and the
	// store's dir check sees only its own leftovers.
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(func() {
		plug.Close(context.Background())
		h.CloseBackground()
		delivery.Close()
		reg.Close()
		_ = store.Close()
	})
	return &acpStack{h: h, reg: reg, store: store, db: filepath.Join(dir, "state.db"), plug: plug, root: root, exe: service.ShellQuote(exe), commands: commands}
}

func (s *acpStack) chatTurns(t *testing.T, peerID proto.PeerID, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var turns []string
		for _, e := range s.reg.GetEvents() {
			if e["type"] != "chat_turn" {
				continue
			}
			if e["peer_id"] == string(peerID) {
				turns = append(turns, fmt.Sprint(e["role"], ": ", e["text"]))
			}
		}
		if len(turns) >= n {
			return turns
		}
		if time.Now().After(deadline) {
			t.Fatalf("chat turns %q, want %d", turns, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An agy spawn runs no pane: the daemon starts the agent over ACP, the peer
// is on the mesh at once, and the opening message is its first prompt,
// delivered through the same notify path as any message.
func TestSpawningAgyRunsItOverACPAndDeliversTheOpeningMessage(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend, message := proto.AgentAntigravity, "write the tests"
	resp, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", Message: &message, FromPeer: "orchestrator"})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if !resp.OK || resp.PeerID == nil || resp.RegistrationState != "registered" || resp.SeedState != "queued" || resp.TmuxSession != "" {
		t.Fatalf("spawn answered %+v", resp)
	}
	id := proto.PeerID(*resp.PeerID)
	// Accepted into its inbox, the task is its description, as a delivered
	// seed's is (#1433 review).
	if p, _ := s.reg.GetPeer(id); p == nil || p.Description != taskLine(message) {
		t.Fatalf("description %+v, want the task", p)
	}
	turns := s.chatTurns(t, id, 2)
	if !strings.HasPrefix(turns[0], "user: ") || !strings.Contains(turns[0], message) || !strings.Contains(turns[0], "orchestrator") {
		t.Fatalf("first prompt %q, want the opening message from its sender", turns[0])
	}
	if !strings.HasPrefix(turns[1], "assistant: ") || !strings.Contains(turns[1], message) {
		t.Fatalf("reply %q", turns[1])
	}

	// No socket, yet reachable: repair leaves it on the mesh and the peer
	// view says it can be reached.
	s.reg.LazyRepair(ctx)
	p, ok := s.reg.GetPeer(id)
	if !ok || p.Status == proto.StatusOffline || p.PaneID != nil {
		t.Fatalf("after repair: %+v", p)
	}
	if info := s.h.peerToInfoWithHealth(ctx, p, nil); !info.WSConnected {
		t.Fatalf("peer view %+v: an ACP peer is reachable", info)
	}

	// Kill goes through the plug.
	kind, err := s.h.stopOwnedPeer(ctx, p)
	if err != nil || kind != "acp" {
		t.Fatalf("stop: %q, %v", kind, err)
	}
	if s.plug.Owns(p) || s.h.DeliveryTransport().IsConnected(id) {
		t.Fatal("a stopped ACP peer is still carried")
	}
}

// Without the plug an agy spawn fails loudly rather than open a pane.
func TestSpawningAgyWithoutACPFailsLoudly(t *testing.T) {
	s := newACPStack(t)
	s.h.acp = nil
	backend := proto.AgentAntigravity
	_, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev"})
	spawnErr, ok := err.(*service.SpawnError)
	if !ok || spawnErr.Status != 503 {
		t.Fatalf("spawn: %v", err)
	}
}

// An ACP spawn gets the checks a pane spawn gets.
func TestSpawningAgyOutsideTheAllowedPathsIsRefused(t *testing.T) {
	s := newACPStack(t)
	backend := proto.AgentAntigravity
	_, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: t.TempDir(), Backend: &backend, Circle: "dev"})
	spawnErr, ok := err.(*service.SpawnError)
	if !ok || spawnErr.Status != 403 {
		t.Fatalf("spawn: %v", err)
	}
	if peers := s.reg.GetAllPeers(); len(peers) != 0 {
		t.Fatalf("a refused spawn registered %v", peers)
	}
}

// A seed the live transport could not take still lands in the peer's
// inbox, its queue, which its worker reads (#1433): reported queued, never
// delivered, and waiting there.
func TestAnAgySeedTheTransportMissedWaitsInItsInbox(t *testing.T) {
	s := newACPStack(t)
	// A plug the delivery path does not carry: the seed finds no transport.
	stray := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	t.Cleanup(func() { stray.Close(context.Background()) })
	s.h.acp = stray
	backend, message := proto.AgentAntigravity, "write the tests"
	resp, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", Message: &message})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if resp.SeedState != "queued" || len(resp.Warnings) != 0 {
		t.Fatalf("spawn answered %+v, want the seed reported queued", resp)
	}
	rows, _ := s.store.ListDeliveries(context.Background(), string(*resp.PeerID), 5, time.Time{})
	if len(rows) != 1 || rows[0].Text != message {
		t.Fatalf("inbox %+v, want the seed waiting", rows)
	}
}

func (s *acpStack) spawnAgy(t *testing.T) proto.PeerID {
	t.Helper()
	backend := proto.AgentAntigravity
	resp, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev"})
	if err != nil || resp.PeerID == nil {
		t.Fatalf("spawn: %+v %v", resp, err)
	}
	return proto.PeerID(*resp.PeerID)
}

func (s *acpStack) prompt(t *testing.T, id proto.PeerID, text string) {
	t.Helper()
	res, err := s.h.ask.delivery.Notify(context.Background(), service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: text, BypassCircle: true})
	// Accepted into the agent's inbox: queued, not yet delivered (#1433).
	if err != nil || res.Status != "queued" || res.DeliveryState != "queued" || res.Reason != "transport_queued" {
		t.Fatalf("notify %s: %+v %v", id, res, err)
	}
}

// Restart takes the session back in a new agent under the same peer_id: the
// conversation goes on, and the peer is on the mesh before restart answers.
func TestRestartingAnAgyPeerLoadsItsSessionInANewAgent(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "PELICAN-7319")
	s.chatTurns(t, id, 2)
	before, _ := s.reg.GetPeer(id)
	oldPID := *before.AgentPID

	dry, err := s.h.restartPeer(ctx, string(before.DisplayName), RestartPeerRequest{DryRun: true})
	if err != nil || dry.Outcome != restartOutcomePlanned || dry.ResumeMode != "resumed" || dry.RuntimeSessionID == "" {
		t.Fatalf("dry run %+v %v", dry, err)
	}
	result, err := s.h.restartPeer(ctx, string(before.DisplayName), RestartPeerRequest{})
	if err != nil || result.Outcome != restartOutcomeRestarted || result.NewPeerID != string(id) || result.Failed != nil {
		t.Fatalf("restart %+v %v", result, err)
	}
	after, ok := s.reg.GetPeer(id)
	if !ok || after.Status == proto.StatusOffline || after.AgentPID == nil || *after.AgentPID == oldPID || runtimeSessionIDFromMetadata(after.Metadata) == nil || *runtimeSessionIDFromMetadata(after.Metadata) != dry.RuntimeSessionID {
		t.Fatalf("after restart %+v: online, a new pid, the same session", after)
	}
	if last, _ := s.h.lastRestart(string(after.DisplayName), nil); last == nil || last.RestartID != result.RestartID {
		t.Fatalf("last restart %+v", last)
	}
	s.prompt(t, id, "recall")
	if turns := s.chatTurns(t, id, 4); !strings.Contains(turns[3], "PELICAN-7319") {
		t.Fatalf("turns %q: the restarted agent remembers", turns)
	}
}

// A daemon restart takes an agy peer back under its peer_id, loads its
// session, and hands it the mail queued while it was down.
func TestADaemonRestartTakesAgyPeersBackWithTheirMail(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "PELICAN-7319")
	s.chatTurns(t, id, 2)
	s.plug.Close(ctx) // the daemon stops
	if p, _ := s.reg.GetPeer(id); p.Status != proto.StatusOffline {
		t.Fatalf("after shutdown: %s", p.Status)
	}
	queued, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "while you were away", BypassCircle: true})
	if err != nil || queued.DeliveryState != "queued" {
		t.Fatalf("notify to a stopped agy peer: %+v %v", queued, err)
	}

	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	p, ok := s.reg.GetPeer(id)
	if !ok || p.Status == proto.StatusOffline || !next.Owns(p) {
		t.Fatalf("after adoption %+v: back on the mesh, run by the new daemon", p)
	}
	turns := s.chatTurns(t, id, 4)
	if !strings.Contains(turns[2], "while you were away") {
		t.Fatalf("turns %q: the queued mail is its next prompt", turns)
	}
	if left, _ := s.store.ListDeliveries(ctx, string(id), 10, time.Time{}); len(left) != 0 {
		t.Fatalf("queue %v after replay, want empty", left)
	}
	s.prompt(t, id, "recall")
	if turns := s.chatTurns(t, id, 6); !strings.Contains(turns[5], "PELICAN-7319") {
		t.Fatalf("turns %q: the loaded session remembers", turns)
	}
	adopted := false
	for _, e := range s.reg.GetEvents() {
		adopted = adopted || (e["type"] == "acp_peer_adopted" && e["peer_id"] == string(id))
	}
	if !adopted {
		t.Fatal("no acp_peer_adopted event")
	}
}

// A session whose path today's spawn config refuses (here, it is gone) is
// not taken back: it is marked lost and journaled, and nothing starts.
func TestAnAgySessionTodaysSpawnConfigRefusesIsNotTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.plug.Close(ctx)
	adoptable, _ := s.plug.Adoptable(ctx, "test-host")
	if len(adoptable) != 1 {
		t.Fatalf("adoptable %v", adoptable)
	}
	if err := os.RemoveAll(s.root); err != nil { // the project is gone
		t.Fatal(err)
	}
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	if _, err := s.h.adoptACP(ctx, adoptable[0]); err == nil {
		t.Fatal("adopted a session whose path is gone")
	}
	if p, _ := s.reg.GetPeer(id); p.Status != proto.StatusOffline || next.Owns(p) {
		t.Fatalf("peer %+v started", p)
	}
	if again, _ := next.Adoptable(ctx, "test-host"); len(again) != 0 {
		t.Fatalf("adoptable %v after a refusal, want none", again)
	}
	failed := false
	for _, e := range s.reg.GetEvents() {
		failed = failed || (e["type"] == "acp_adopt_failed" && e["peer_id"] == string(id))
	}
	if !failed {
		t.Fatal("no acp_adopt_failed event")
	}
}

// A session started under the bypass template is not taken back, nor
// restarted, once the user has configured plain agy: the older, broader
// command never runs again. It is marked lost and journaled.
func TestAnAgySessionUnderAnOlderCommandIsNotTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	s.commands[proto.AgentAntigravity] = s.exe + " --dangerously-skip-permissions"
	id := s.spawnAgy(t)
	s.commands[proto.AgentAntigravity] = s.exe // the user switched to plain agy

	p, _ := s.reg.GetPeer(id)
	result, err := s.h.restartPeer(ctx, string(p.DisplayName), RestartPeerRequest{})
	if err != nil || result.Failed == nil || result.Failed.Reason != "spawn_command_changed" {
		t.Fatalf("restart %+v %v: refused before anything stops", result, err)
	}
	if !s.plug.Owns(p) {
		t.Fatal("a refused restart stopped the peer")
	}

	s.plug.Close(ctx)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	if p, _ := s.reg.GetPeer(id); p.Status != proto.StatusOffline || next.Owns(p) {
		t.Fatalf("peer %+v was taken back under the older command", p)
	}
	bindings, _ := s.store.ListBindingsByPeer(ctx, string(id))
	if len(bindings) != 1 || bindings[0].Status != state.BindingLost || bindings[0].Metadata["ended"] != "spawn_command_changed" {
		t.Fatalf("bindings %+v, want one lost with spawn_command_changed", bindings)
	}
	journaled := false
	for _, e := range s.reg.GetEvents() {
		detail, _ := e["detail"].(string)
		journaled = journaled || (e["type"] == "acp_adopt_failed" && e["peer_id"] == string(id) && strings.Contains(detail, "spawn_command_changed"))
	}
	if !journaled {
		t.Fatal("no acp_adopt_failed naming spawn_command_changed")
	}
}

// The same command under today's config is taken back.
func TestAnAgySessionUnderTodaysCommandIsTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	s.commands[proto.AgentAntigravity] = s.exe + " --dangerously-skip-permissions"
	id := s.spawnAgy(t)
	s.plug.Close(ctx)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	if p, _ := s.reg.GetPeer(id); !next.Owns(p) {
		t.Fatalf("peer %+v not taken back", p)
	}
}

// A session spawned with a profile is taken back while the profile still
// resolves to the command it ran.
func TestAnAgySessionWithAProfileIsTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend, profile := proto.AgentAntigravity, "fast"
	resp, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", Profile: &profile})
	if err != nil || resp.PeerID == nil {
		t.Fatalf("spawn: %+v %v", resp, err)
	}
	id := proto.PeerID(*resp.PeerID)
	if spec, _, _ := s.plug.Spec(id); !strings.HasSuffix(spec.Command, " --fast") || spec.Profile != "fast" {
		t.Fatalf("spec %+v", spec)
	}
	s.plug.Close(ctx)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	if p, _ := s.reg.GetPeer(id); !next.Owns(p) {
		t.Fatalf("profiled peer %+v not taken back", p)
	}
}

// An agy peer's inbox is its durable queue, one order for everything
// (#1433). A stop leaves every row for the next process, in order; mail
// queued while it was away joins behind them; an ask settled while it
// waited is dropped when its turn comes, never raised; and a restart's
// opening message runs after the backlog.
func TestAgyInboxKeepsOneOrderAcrossStopsAndRestarts(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	send := func(frame map[string]any) {
		t.Helper()
		if ack, err := s.plug.Transport().SendAndWaitDeliveryAck(ctx, id, frame, time.Second); err != nil || ack["detail"] != "queued in the agent's inbox" {
			t.Fatalf("send %v: %v %v", frame, ack, err)
		}
	}
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "hang"}) // holds the worker
	inbox := func() []string {
		rows, _ := s.store.ListDeliveries(ctx, string(id), 20, time.Time{})
		var texts []string
		for _, r := range rows {
			texts = append(texts, r.Text)
		}
		return texts
	}
	eventually(t, func() bool { return len(inbox()) == 0 })
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "first"})
	cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerName: "orchestrator", ToPeerID: id, Text: "settled"})
	if err != nil {
		t.Fatal(err)
	}
	send(map[string]any{"type": "ask", "from_peer": "orchestrator", "text": "settled", "correlation_id": cid})
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "second"})
	if _, ok := s.h.ask.asks.Close(ctx, cid, "cancelled"); !ok {
		t.Fatal("close the ask")
	}

	s.plug.Close(ctx) // the daemon stops mid-turn
	if got := inbox(); strings.Join(got, ",") != "first,settled,second" {
		t.Fatalf("inbox after the stop %q, want every row kept in order", got)
	}
	if res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "while away", BypassCircle: true}); err != nil || res.DeliveryState != "queued" {
		t.Fatalf("notify while away: %+v %v", res, err)
	}
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	turns := s.userTurns(t, id, 4)
	for i, want := range []string{"hang", "first", "second", "while away"} {
		if !strings.Contains(turns[i], want) || strings.Contains(turns[i], "settled") {
			t.Fatalf("prompts %q: want hang, first, second, while away, and never the settled ask", turns)
		}
	}

	// A restart's opening message joins behind the backlog.
	s.plug = next
	s.prompt(t, id, "hang")
	eventually(t, func() bool { return len(inbox()) == 0 })
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "backlog"})
	p, _ := s.reg.GetPeer(id)
	opening := "opening"
	if res := s.h.restartACP(ctx, p, RestartPeerRequest{Message: &opening}); res.Outcome != restartOutcomeRestarted {
		t.Fatalf("restart: %+v", res)
	}
	turns = s.userTurns(t, id, 7)
	if !strings.Contains(turns[5], "backlog") || !strings.Contains(turns[6], "opening") {
		t.Fatalf("prompts %q: the backlog, then the opening message", turns)
	}
}

// userTurns is the prompts a peer's chat recorded, once there are n.
func (s *acpStack) userTurns(t *testing.T, id proto.PeerID, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var turns []string
		for _, e := range s.reg.GetEvents() {
			if e["type"] == "chat_turn" && e["peer_id"] == string(id) && e["role"] == "user" {
				turns = append(turns, fmt.Sprint(e["text"]))
			}
		}
		if len(turns) >= n {
			return turns
		}
		if time.Now().After(deadline) {
			t.Fatalf("prompts %q, want %d", turns, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A row whose peer can no longer take input when its turn comes is never
// taken: the gate runs before the take, as before a replay, and drops the
// rows itself, so none reads as handed over (#1433 review).
func TestAgyInboxGatesAddressabilityBeforeTheTake(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	s.prompt(t, id, "late")
	rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{})
	if len(rows) != 1 {
		t.Fatalf("inbox %+v", rows)
	}
	late := rows[0].DeliveryID
	var gated atomic.Bool
	s.h.replayGateOverride = func(ctx context.Context, id proto.PeerID, _ string) bool {
		_, _ = s.store.DeleteDeliveriesForPeer(ctx, string(id)) // as dropQueuedIfNotAddressable
		gated.Store(true)
		return true
	}
	p, _ := s.reg.GetPeer(id)
	if res := s.h.restartACP(ctx, p, RestartPeerRequest{}); res.Outcome != restartOutcomeRestarted {
		t.Fatalf("restart: %+v", res)
	}
	eventually(t, gated.Load)
	time.Sleep(200 * time.Millisecond)
	for _, turn := range s.userTurns(t, id, 1) {
		if strings.Contains(turn, "late") {
			t.Fatalf("a row for a peer that cannot take input ran: %q", turn)
		}
	}
	stages, _ := s.store.StagesFor(ctx, late)
	for _, st := range stages {
		if st.Stage == "dequeued" || st.Stage == "thread_input_accepted" {
			t.Fatalf("a gated row read as taken: %+v", stages)
		}
	}
}

// A message to an agy peer in pull mode arrives as a nudge, and stays
// unread until fetched: the inbox's handoff does not mark it read (#1433
// review).
func TestAgyPullNudgeLeavesItsMessageUnread(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	if _, err := s.h.setMessageDelivery(ctx, string(id), "pull"); err != nil {
		t.Fatal(err)
	}
	res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "the body", BypassCircle: true})
	if err != nil || res.MessageID == "" {
		t.Fatalf("notify: %+v %v", res, err)
	}
	turns := s.userTurns(t, id, 1)
	if !strings.Contains(turns[0], "read(") {
		t.Fatalf("pull mode prompt %q, want the nudge", turns[0])
	}
	time.Sleep(100 * time.Millisecond) // past the handoff
	if msg, err := s.store.PeerMessage(ctx, res.MessageID); err != nil || msg == nil || msg.ReadAt != "" {
		t.Fatalf("message after the nudge ran: %+v %v, want unread", msg, err)
	}
}

// An agy peer that is not running keeps its inbox's policy: a setting that
// disables queueing means the inbox default, the cap refuses rather than
// drops, and a row queued while it starts wakes it (#1433 review).
func TestAgyInboxPolicyHoldsWhileItIsDown(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.plug.Close(ctx) // down
	var woken []proto.PeerID
	s.h.ask.delivery.WithQueueConfig(0, 2).WithQueuedHook(func(id proto.PeerID) { woken = append(woken, id) })
	for _, text := range []string{"one", "two"} {
		if res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: text, BypassCircle: true}); err != nil || res.DeliveryState != "queued" {
			t.Fatalf("notify %s while down: %+v %v", text, res, err)
		}
	}
	_, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "three", BypassCircle: true})
	var refused *service.DeliveryInjectionError
	if !errors.As(err, &refused) || refused.Detail != "the agent's inbox is full" {
		t.Fatalf("past the cap: %v", err)
	}
	rows, _ := s.store.ListDeliveries(ctx, string(id), 10, time.Time{})
	// Each send wakes the worker, the refused one too (a stalled worker
	// resumes on it).
	if len(rows) != 2 || rows[0].Text != "one" || len(woken) != 3 || woken[0] != id {
		t.Fatalf("inbox %+v woken %v, want one and two kept and every send's wake", rows, woken)
	}
}

// A full push to an agy peer is queued in its inbox, not delivered: its
// message stays unread until its prompt is handed over, then reads
// (#1433 review).
func TestAgyPushIsReadOnlyWhenHandedOver(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "the body", BypassCircle: true})
	if err != nil || !res.Queued() || res.MessageID == "" {
		t.Fatalf("notify: %+v %v", res, err)
	}
	if msg, _ := s.store.PeerMessage(ctx, res.MessageID); msg == nil || msg.ReadAt != "" {
		t.Fatalf("queued behind a turn, read already: %+v", msg)
	}
	// A broadcast too: sent, and queued behind the same turn.
	if sent, failed := s.h.ask.delivery.Broadcast(ctx, "orchestrator", "to all", nil, true); len(sent) != 1 || len(failed) != 0 {
		t.Fatalf("broadcast: %v %v", sent, failed)
	}
	unread := func() int {
		msgs, _ := s.store.ListPeerMessages(ctx, state.PeerMessageFilter{PeerID: string(id), UnreadOnly: true, Limit: 10})
		return len(msgs)
	}
	if n := unread(); n != 2 {
		t.Fatalf("%d unread, want the notify and the broadcast both waiting", n)
	}
	p, _ := s.reg.GetPeer(id)
	if r := s.h.restartACP(ctx, p, RestartPeerRequest{}); r.Outcome != restartOutcomeRestarted {
		t.Fatalf("restart: %+v", r)
	}
	eventually(t, func() bool { return unread() == 0 })
}

// An agy peer's queue is its inbox, read only by its worker: a Stop-hook or
// CLI drain takes nothing from it, and an ask queued behind a turn answers
// deferred, not yet delivered (#1433 review).
func TestAgyInboxHasOneReaderAndQueuedAsksAreDeferred(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	res, err := s.h.ask.delivery.DeliverAsk(ctx, service.DeliverAskParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "which port?", CorrelationID: "ask-deferred-1", BypassCircle: true})
	if err != nil || res.Transport != "deferred" {
		t.Fatalf("ask behind a turn: %+v %v, want deferred", res, err)
	}
	drained, err := s.h.drainReadable(ctx, id, 10)
	if err != nil || len(drained) != 0 {
		t.Fatalf("drain took %+v %v from an agy inbox", drained, err)
	}
	if rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); len(rows) != 1 {
		t.Fatalf("inbox %+v, want the ask still waiting", rows)
	}
}

// The human's notify to an idle agy peer is its conversation's sent item,
// read once agy takes it, however soon the inbox hands it over after the
// send (#1433 review).
func TestAHumansNotifyToAgyReadsWhenHandedOver(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	inbox := service.NewInbox(s.store, s.reg, s.h.DeliveryTransport(), s.h.ask.asks, config.HumanConfig{})
	humanID, humanName, err := service.RegisterHumanPeer(ctx, s.reg, "prass", "m")
	if err != nil {
		t.Fatal(err)
	}
	inbox.SetHuman(humanID, humanName)
	s.h.ask.delivery.WithInbox(inbox)
	s.h.WithInbox(inbox)
	s.h.registerConversationRoutes(http.NewServeMux()) // the read receipt hook, as main wires it
	id := s.spawnAgy(t)
	for i := 0; i < 5; i++ {
		res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "prass", ToPeer: string(id), Text: fmt.Sprintf("note %d", i), BypassCircle: true})
		if err != nil || !res.Queued() {
			t.Fatalf("notify: %+v %v", res, err)
		}
		eventually(t, func() bool {
			item, _ := s.store.OutboundItemByTrace(ctx, res.DeliveryID)
			return item != nil && item.ReadAt != ""
		})
	}
}

// An ask-many child queued in an agy peer's inbox is deferred, not
// delivered; and a full agy inbox answers 429, backpressure, never 403
// (#1433 review).
func TestAgyAskManyChildIsDeferredAndAFullInboxIs429(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	out, err := s.h.openAskMany(ctx, AskManyRequest{FromPeer: "orchestrator", ToPeers: []string{string(id)}, Text: "which port?", BypassCircle: true})
	if err != nil || len(out.Children) != 1 || out.Children[0].Delivered || !out.Children[0].Deferred {
		t.Fatalf("ask-many %+v %v, want the child deferred", out, err)
	}
	s.h.ask.delivery.WithQueueConfig(0, 1)
	s.plug.WithQueueConfig(0, 1)
	_, err = s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "past the cap", BypassCircle: true})
	if !service.IsInboxFull(err) {
		t.Fatalf("notify past the cap: %v", err)
	}
	rec := httptest.NewRecorder()
	(&MessagingRoutes{}).writeNotifyError(rec, ctx, notifyRequest{}, "", err)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("full inbox answered %d %s", rec.Code, rec.Body.String())
	}
}

// A send expecting replies from several recipients reports an agy child
// waiting in its inbox as deferred, as a one-recipient send does, never
// delivered (#1433 review).
func TestAMultiRecipientSendReportsAnAgyChildDeferred(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	a, b := s.spawnAgy(t), s.spawnAgy(t)
	for _, id := range []proto.PeerID{a, b} {
		s.prompt(t, id, "hang")
	}
	eventually(t, func() bool {
		ra, _ := s.store.ListDeliveries(ctx, string(a), 5, time.Time{})
		rb, _ := s.store.ListDeliveries(ctx, string(b), 5, time.Time{})
		return len(ra) == 0 && len(rb) == 0
	})
	pa, _ := s.reg.GetPeer(a)
	pb, _ := s.reg.GetPeer(b)
	res, err := s.h.sendMail(ctx, s.h.ask.delivery, SendRequest{FromPeer: "orchestrator", To: []any{string(pa.DisplayName), string(pb.DisplayName)}, Message: "which port?", ExpectReply: true})
	if err != nil || len(res.Recipients) != 2 {
		t.Fatalf("send: %+v %v", res, err)
	}
	for _, r := range res.Recipients {
		if r.State != "deferred" {
			t.Fatalf("recipient %+v, want deferred", r)
		}
	}
}

// A socket replay never reads an agy peer's inbox: its worker is the one
// reader, so a row is neither diverted to a socket nor handed over twice
// (#1433 review).
func TestASocketReplayLeavesAnAgyInboxAlone(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	if _, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "waits", BypassCircle: true}); err != nil {
		t.Fatal(err)
	}
	p, _ := s.reg.GetPeer(id)
	conn, done := dummyConn(t) // a socket attached under its peer_id
	defer done()
	s.h.transport.Connect(ctx, &service.ConnectionInfo{SessionID: id, WS: conn})
	s.h.flushQueuedDeliveries(ctx, conn, id, p.DisplayName)
	rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{})
	if len(rows) != 1 || rows[0].Text != "waits" {
		t.Fatalf("inbox after a socket replay %+v, want its row left to the worker", rows)
	}
	if s.h.heldOn(id, rows[0].DeliveryID, conn) || state.ReplayAttempts(rows[0]) != 0 {
		t.Fatalf("the socket replay took the agy row: held %v attempts %d", s.h.heldOn(id, rows[0].DeliveryID, conn), state.ReplayAttempts(rows[0]))
	}
}

// #1197: an agy conversation started outside the mesh is adopted by id under
// a new peer_id, in its own directory; an unknown id, another directory, a
// conversation the mesh runs and a non-ACP backend are refused, loudly.
func TestAdoptingAnOutsideAgyConversation(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	t.Setenv(acptest.SessionsEnv, "s-outside="+s.root)
	memory := filepath.Join(s.root, acptest.MemoryFile+"-"+fmt.Sprintf("%x", sha256.Sum256([]byte("s-outside")))[:16])
	if err := os.WriteFile(memory, []byte("told-before-the-adopt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-outside")})
	if err != nil || resp.PeerID == nil || len(resp.Warnings) != 1 {
		t.Fatalf("adopt: %+v %v", resp, err)
	}
	if _, session, ok := s.plug.Spec(proto.PeerID(*resp.PeerID)); !ok || session != "s-outside" {
		t.Fatalf("the peer runs %q, want s-outside", session)
	}
	// The conversation goes on: what it was told before the adopt, outside
	// the mesh, the adopted peer still knows.
	s.prompt(t, proto.PeerID(*resp.PeerID), "recall")
	if turns := s.chatTurns(t, proto.PeerID(*resp.PeerID), 2); !strings.Contains(turns[len(turns)-1], "told-before-the-adopt") {
		t.Fatalf("recall after the adopt: %q", turns)
	}
	status := func(err error) int {
		var se *service.SpawnError
		if !errors.As(err, &se) {
			return 0
		}
		return se.Status
	}
	code := func(err error) any {
		var se *service.SpawnError
		if !errors.As(err, &se) {
			return nil
		}
		detail, _ := se.Detail.(map[string]any)
		return detail["error"]
	}
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-outside")}); status(err) != 409 {
		t.Fatalf("a second adopt of a live peer's conversation: %v", err)
	}
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-nope")}); status(err) != 404 {
		t.Fatalf("an unknown id: %v", err)
	}
	other := filepath.Join(s.root, "other")
	_ = os.MkdirAll(other, 0o755)
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: other, Backend: &backend, Circle: "dev", SessionID: strPtr("s-outside-2")}); status(err) != 404 {
		t.Fatalf("an id the agent lists nowhere: %v", err)
	}
	t.Setenv(acptest.SessionsEnv, "s-elsewhere="+s.root)
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: other, Backend: &backend, Circle: "dev", SessionID: strPtr("s-elsewhere")}); status(err) != 422 || !strings.Contains(err.Error(), s.root) {
		t.Fatalf("another directory: %v", err)
	}
	claude := proto.AgentClaudeCode
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &claude, Circle: "dev", SessionID: strPtr("x")}); status(err) != 422 || code(err) != "session_id_unsupported" {
		t.Fatalf("a non-ACP backend: %v", err)
	}
}

// A conversation whose peer ended on its own (its binding lost) can be
// adopted again, and takes that peer back (one conversation, one identity):
// only in the peer's own circle, since an adopt never moves a peer across
// circles, and with the mail queued for it while it was away.
func TestReAdoptingAConversationTakesItsPeerBackInItsCircle(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	t.Setenv(acptest.SessionsEnv, "s-again="+s.root)
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-again")})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, "s-again", nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	s.exitSettled(t, id)
	away, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "said-while-away", BypassCircle: true})
	if err != nil || !away.Queued() {
		t.Fatalf("notify while away: %+v %v", away, err)
	}
	_, err = s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "ops", SessionID: strPtr("s-again")})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != 409 || se.Detail.(map[string]any)["error"] != "session_circle_mismatch" {
		t.Fatalf("re-adopt in another circle: %v", err)
	}
	again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-again")})
	if err != nil || again.PeerID == nil || proto.PeerID(*again.PeerID) != id {
		t.Fatalf("re-adopt in its circle: %+v %v, want %s back", again, err, id)
	}
	if p, ok := s.reg.GetPeer(id); !ok || p.Circle != "dev" {
		t.Fatalf("re-adopted peer %+v", p)
	}
	eventually(t, func() bool {
		queued, _ := s.store.ListDeliveries(ctx, string(id), 100, time.Time{})
		return len(queued) == 0
	})
}

// An operator close (kill, or DELETE /peers/{name}) of a peer whose agent
// had already exited archives its conversation: the next adopt is a new
// peer, still in the conversation's own circle (#1298 review).
func TestAConversationWhoseExitedPeerWasClosedAdoptsAnew(t *testing.T) {
	for _, how := range []string{"kill", "delete"} {
		t.Run(how, func(t *testing.T) {
			s := newACPStack(t)
			ctx := context.Background()
			backend := proto.AgentAntigravity
			t.Setenv(acptest.SessionsEnv, "s-closed="+s.root)
			first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-closed")})
			if err != nil || first.PeerID == nil {
				t.Fatalf("adopt: %+v %v", first, err)
			}
			id := proto.PeerID(*first.PeerID)
			s.prompt(t, id, "exit")
			eventually(t, func() bool {
				b, _ := s.store.GetByRuntimeSession(ctx, "s-closed", nil, nil)
				return b != nil && b.Status == state.BindingLost
			})
			s.exitSettled(t, id)
			if how == "kill" {
				if _, err := s.h.killPeer(ctx, KillPeerRequest{PeerIdentifier: string(id)}); err != nil {
					t.Fatalf("kill the exited peer: %v", err)
				}
			} else if code, msg := s.h.unregisterPeerImpl(httptest.NewRequest(http.MethodDelete, "/peers/"+string(id), nil), string(id), nil, true); code != http.StatusOK {
				t.Fatalf("delete the exited peer: %d %s", code, msg)
			}
			if b, _ := s.store.GetByRuntimeSession(ctx, "s-closed", nil, nil); b == nil || b.Status != state.BindingArchived {
				t.Fatalf("binding after the close = %+v, want archived", b)
			}
			_, err = s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "ops", SessionID: strPtr("s-closed")})
			var se *service.SpawnError
			if !errors.As(err, &se) || se.Status != 409 || se.Detail.(map[string]any)["error"] != "session_circle_mismatch" {
				t.Fatalf("adopt in another circle after the close: %v", err)
			}
			again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-closed")})
			if err != nil || again.PeerID == nil || proto.PeerID(*again.PeerID) == id {
				t.Fatalf("adopt after the close: %+v %v, want a new peer", again, err)
			}
		})
	}
}

// An archived conversation (its peer closed by an operator) never gives that
// peer's id back, even once the registry has forgotten the retirement: its
// next adopt is a new peer, and only in its own circle (#1298 review).
func TestAnArchivedConversationNeverRevivesItsClosedPeer(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	session, old := "s-archived", "repow-dev-closedlongago"
	path, err := filepath.EvalSymlinks(s.root) // the path an adopt records
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(acptest.SessionsEnv, session+"="+path)
	source := service.ACPSourceURI(session)
	if _, err := s.store.UpsertObservation(ctx, state.Observation{
		PeerID: &old, Backend: string(backend), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Status: state.BindingArchived, Metadata: map[string]any{"container": service.ACPInProcess, "circle": "dev"},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "ops", SessionID: strPtr(session)})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != 409 || !strings.Contains(fmt.Sprint(se.Detail), "closed peer") {
		t.Fatalf("adopt in another circle = %v, want 409 naming the closed peer", err)
	}
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: strPtr(session)})
	if err != nil || got.PeerID == nil || *got.PeerID == old {
		t.Fatalf("adopt = %+v %v, want a new peer, not %s", got, err, old)
	}
}

// A conversation whose peer was closed before this release (its binding left
// lost, the close known only by its retirement record) adopts as a new peer,
// never the closed id (#1298 review).
func TestAConversationClosedBeforeTheUpgradeAdoptsAsANewPeer(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	session, old := "s-legacy", "repow-dev-closedbefore"
	path, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(acptest.SessionsEnv, session+"="+path)
	source := service.ACPSourceURI(session)
	if _, err := s.store.UpsertObservation(ctx, state.Observation{
		PeerID: &old, Backend: string(backend), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Status: state.BindingLost, Metadata: map[string]any{"container": service.ACPInProcess, "circle": "dev", "ended": "acp_exited"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reg.ClosePeer(ctx, proto.PeerID(old), "operator_close"); err != nil {
		t.Fatal(err)
	}
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: strPtr(session)})
	if err != nil || got.PeerID == nil || *got.PeerID == old {
		t.Fatalf("adopt = %+v %v, want a new peer, not %s", got, err, old)
	}
	if b, _ := s.store.GetByRuntimeSession(ctx, session, nil, nil); b == nil || b.PeerID == nil || *b.PeerID != *got.PeerID || b.Status != state.BindingActive {
		t.Fatalf("binding after the adopt = %+v, want the new peer's", b)
	}
}

// A re-adopted peer takes back its inbox: the mail queued while it was lost
// goes first, in order, and the opening message after it (#1197).
func TestAReAdoptedPeerTakesAllItsQueuedMail(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	s.h.ask.delivery.WithQueueConfig(86400, 100)
	backend := proto.AgentAntigravity
	t.Setenv(acptest.SessionsEnv, "s-backlog="+s.root)
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-backlog")})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, "s-backlog", nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	s.exitSettled(t, id)
	const backlog = 30
	for i := 0; i < backlog; i++ {
		res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: fmt.Sprintf("away %d", i), BypassCircle: true})
		if err != nil || !res.Queued() {
			t.Fatalf("notify %d: %+v %v", i, res, err)
		}
	}
	opening := "OPENING-4471"
	again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-backlog"), Message: &opening})
	if err != nil || again.PeerID == nil || proto.PeerID(*again.PeerID) != id {
		t.Fatalf("re-adopt: %+v %v", again, err)
	}
	if again.SeedState != "queued" {
		t.Fatalf("seed_state = %q, want queued behind the backlog", again.SeedState)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		queued, _ := s.store.ListDeliveries(ctx, string(id), 200, time.Time{})
		if len(queued) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d queued messages never reached the re-adopted peer", len(queued), backlog)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The opening message is the last prompt: every queued one came first.
	deadline = time.Now().Add(10 * time.Second)
	for {
		var away, at int
		order := -1
		for _, e := range s.reg.GetEvents() {
			if e["type"] != "chat_turn" || e["peer_id"] != string(id) || e["role"] != "user" {
				continue
			}
			text := fmt.Sprint(e["text"])
			switch {
			case strings.Contains(text, opening):
				order = at
			case strings.Contains(text, "away "):
				away++
			}
			at++
		}
		if order >= 0 {
			if order < at-1 || away != backlog {
				t.Fatalf("the opening message was prompt %d of %d, with %d of %d queued before it", order+1, at, away, backlog)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the opening message never reached the re-adopted peer")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// On a case-insensitive volume, re-adopting a lost conversation with another
// spelling of its directory takes the lost peer back, not a new one, so its
// mail is not stranded (#1298 review).
func TestReAdoptingWithAnotherSpellingOfTheDirectoryKeepsThePeer(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	dir := filepath.Join(s.root, "App")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(s.root, "app")
	if _, err := os.Stat(other); err != nil {
		t.Skip("a case-sensitive volume: App and app are two directories")
	}
	backend := proto.AgentAntigravity
	t.Setenv(acptest.SessionsEnv, "s-case="+dir)
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: dir, Backend: &backend, Circle: "dev", SessionID: strPtr("s-case")})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, "s-case", nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	s.exitSettled(t, id)
	again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: other, Backend: &backend, Circle: "dev", SessionID: strPtr("s-case")})
	if err != nil || again.PeerID == nil {
		t.Fatalf("re-adopt as %s: %+v %v", other, again, err)
	}
	if proto.PeerID(*again.PeerID) != id {
		t.Fatalf("re-adopt as %s made %s, want the lost peer %s back", other, *again.PeerID, id)
	}
}

// An operator close of an agy peer whose start, restart or exit holds its
// lifecycle reservation is refused as busy, with when to retry, and leaves
// the peer running; once the reservation is free the close goes (#1197).
func TestAnOperatorCloseOfAHeldPeerIsBusy(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	release, err := s.h.acp.Hold(id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.h.killPeer(ctx, KillPeerRequest{PeerIdentifier: string(id)})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != http.StatusConflict {
		t.Fatalf("kill of a held peer: %v, want 409 busy", err)
	}
	if detail := se.Detail.(map[string]any); detail["error"] != "busy" || detail["retry_after_seconds"] == nil {
		t.Fatalf("kill detail = %v, want busy with a retry hint", detail)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/peers/"+string(id), nil)
	req.SetPathValue("name", string(id))
	s.h.handleDeletePeer(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusConflict || body["error"] != "busy" || body["retry_after_seconds"] == nil || body["detail"] == "" {
		t.Fatalf("DELETE of a held peer: %d %v, want 409 busy with a retry hint", rec.Code, body)
	}
	if p, ok := s.reg.GetPeer(id); !ok || p == nil {
		t.Fatal("a refused close removed the peer")
	}
	release()
	if _, err := s.h.killPeer(ctx, KillPeerRequest{PeerIdentifier: string(id)}); err != nil {
		t.Fatalf("kill once free: %v", err)
	}
}

// An archived binding is history even once its peer's retirement record has
// expired: the conversation adopts as a new peer, never the closed id
// (#1197).
func TestAnArchivedBindingOutlivesItsRetirement(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	session, old := "s-archived", "repow-dev-closedlongago"
	path, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(acptest.SessionsEnv, session+"="+path)
	source := service.ACPSourceURI(session)
	if _, err := s.store.UpsertObservation(ctx, state.Observation{
		PeerID: &old, Backend: string(backend), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Status: state.BindingArchived, Metadata: map[string]any{"container": service.ACPInProcess, "circle": "dev", "ended": "operator_close"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: strPtr(session)})
	if err != nil || got.PeerID == nil || *got.PeerID == old {
		t.Fatalf("adopt = %+v %v, want a new peer, not %s", got, err, old)
	}
}

// A close whose archive cannot be written fails, and leaves the peer
// registered for a retry: reporting success would strand an active binding
// that refuses every adopt of the conversation (#1197 review).
func TestACloseThatCannotArchiveFailsAndKeepsThePeer(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	db, err := sql.Open("sqlite", "file:"+s.db)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER no_archive BEFORE UPDATE ON session_bindings WHEN NEW.status = 'archived' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = s.h.killPeer(ctx, KillPeerRequest{PeerIdentifier: string(id)})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != http.StatusInternalServerError {
		t.Fatalf("kill with no archive = %v, want kill_failed", err)
	}
	if p, ok := s.reg.GetPeer(id); !ok || p == nil {
		t.Fatal("a failed close removed the peer")
	} else if p.Status != proto.StatusOffline {
		t.Fatalf("a peer whose agy the failed close stopped is %s, want offline", p.Status)
	}
	if _, err := db.Exec(`DROP TRIGGER no_archive`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.killPeer(ctx, KillPeerRequest{PeerIdentifier: string(id)}); err != nil {
		t.Fatalf("the retried close: %v", err)
	}
	if b, _ := s.store.GetByRuntimeSession(ctx, mustSession(t, s, id), nil, nil); b == nil || b.Status != state.BindingArchived {
		t.Fatalf("binding after the retry = %+v, want archived", b)
	}
}

func mustSession(t *testing.T, s *acpStack, id proto.PeerID) string {
	t.Helper()
	bindings, err := s.store.ListBindingsByPeer(context.Background(), string(id))
	if err != nil || len(bindings) == 0 || bindings[0].RuntimeSessionID == nil {
		t.Fatalf("bindings of %s: %v %v", id, bindings, err)
	}
	return *bindings[0].RuntimeSessionID
}

// exitSettled waits for id's exit bookkeeping to finish: its binding turns
// lost under the lifecycle reservation, which is released just after, and a
// close or adopt meanwhile is (rightly) busy.
func (s *acpStack) exitSettled(t *testing.T, id proto.PeerID) {
	t.Helper()
	eventually(t, func() bool {
		release, err := s.plug.Hold(id)
		if err != nil {
			return false
		}
		release()
		return true
	})
}

// Closing a peer of another backend never touches agy conversations: with
// the store unreadable, a claude-code kill still closes its peer (#1197
// review).
func TestANonAgyCloseNeverWaitsOnAgyConversations(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	path := s.root
	id, _, err := s.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "dev", Backend: proto.AgentClaudeCode, Path: &path, Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.store.Close()
	if _, err := s.h.killPeer(ctx, KillPeerRequest{PeerIdentifier: string(id)}); err != nil {
		t.Fatalf("kill of a claude-code peer: %v", err)
	}
	if p, ok := s.reg.GetPeer(id); ok && p != nil {
		t.Fatal("the closed peer is still registered")
	}
}

// A lost peer's conversation that agy now lists in another directory is not
// re-adopted under a new peer_id, which would strand the lost peer's inbox:
// it is refused, naming the peer and its directory (#1197 review).
func TestReAdoptingFromAMovedDirectoryIsRefused(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	t.Setenv(acptest.SessionsEnv, "s-moved="+s.root)
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: strPtr("s-moved")})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, "s-moved", nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	s.exitSettled(t, id)
	moved := filepath.Join(s.root, "moved")
	if err := os.Mkdir(moved, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(acptest.SessionsEnv, "s-moved="+moved)
	_, err = s.h.spawnPeer(ctx, SpawnRequest{Path: moved, Backend: &backend, Circle: "dev", SessionID: strPtr("s-moved")})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != http.StatusConflict || se.Detail.(map[string]any)["error"] != "session_path_changed" || se.Detail.(map[string]any)["peer_id"] != string(id) {
		t.Fatalf("re-adopt from a moved directory: %v, want 409 session_path_changed", err)
	}
	if b, _ := s.store.GetByRuntimeSession(ctx, "s-moved", nil, nil); b == nil || *b.PeerID != string(id) || b.Status != state.BindingLost {
		t.Fatalf("binding after the refusal = %+v, want %s's, lost", b, id)
	}
}

// A daemon with the ACP plug says it adopts agy conversations, so a client
// can tell it from one that would ignore session_id (#1197 review).
func TestSpawnConfigNamesTheBackendsThatAdopt(t *testing.T) {
	s := newACPStack(t)
	rec := httptest.NewRecorder()
	s.h.handleSpawnConfig(rec, httptest.NewRequest(http.MethodGet, "/spawn/config", nil))
	var cfg SpawnConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.SessionAdoption) != 1 || cfg.SessionAdoption[0] != proto.AgentAntigravity {
		t.Fatalf("session_adoption = %v, want antigravity", cfg.SessionAdoption)
	}
}

// A session_id given empty is refused, never read as a fresh spawn that
// would take the opening message to a new conversation (#1197 review).
func TestAnEmptySessionIDIsRefused(t *testing.T) {
	s := newACPStack(t)
	backend := proto.AgentAntigravity
	empty, opening := "", "hello"
	_, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: &empty, Message: &opening})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != http.StatusUnprocessableEntity || se.Detail.(map[string]any)["error"] != "invalid_session_id" {
		t.Fatalf("an empty session_id: %v, want 422 invalid_session_id", err)
	}
	var req SpawnRequest
	if err := json.Unmarshal([]byte(`{"session_id": ""}`), &req); err != nil || req.SessionID == nil {
		t.Fatalf("an empty session_id on the wire decodes as %v %v, want present", req.SessionID, err)
	}
}

// A pre-upgrade close whose retirement the registry no longer holds in
// memory (older than its load window) still adopts as a fresh peer: the
// claim archives the closed peer's lost binding, so the registry cannot
// give the closed id back, and nothing is left registered under it (#1197
// review).
func TestALegacyCloseBeyondTheRegistrysWindowAdoptsAsANewPeer(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	session, old := "s-ancient", "repow-dev-closedlongago"
	path, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(acptest.SessionsEnv, session+"="+path)
	source := service.ACPSourceURI(session)
	if _, err := s.store.UpsertObservation(ctx, state.Observation{
		PeerID: &old, Backend: string(backend), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Status: state.BindingLost, Metadata: map[string]any{"container": service.ACPInProcess, "circle": "dev", "ended": "acp_exited"},
	}); err != nil {
		t.Fatal(err)
	}
	// Written to the store only, as an old close the registry did not load.
	if err := s.store.Retire(ctx, proto.PeerID(old), time.Now().Add(-100*time.Hour), true); err != nil {
		t.Fatal(err)
	}
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: strPtr(session)})
	if err != nil || got.PeerID == nil || *got.PeerID == old {
		t.Fatalf("adopt = %+v %v, want a new peer, not %s", got, err, old)
	}
	if p, ok := s.reg.GetPeer(proto.PeerID(old)); ok && p != nil {
		t.Fatalf("the closed id is registered: %+v", p)
	}
}

// An adopt whose conversation no binding names is a new peer: an unrelated
// offline agy peer with the same backend, path and circle keeps its id and
// its mail (#1197 review). The conversation's binding alone decides identity,
// never the registry's guess from the name tuple.
func TestANoBindingAdoptNeverTakesAnOfflinePeersIdentity(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	path, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := s.reg.AllocateAndRegister(ctx, peer.AllocateParams{Backend: backend, Path: &path, Circle: "dev", Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.reg.MarkOffline(ctx, other, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(other), Kind: state.DeliveryNotify,
		FromPeerName: "orchestrator", ToPeerName: "agy", Text: "for the other peer"}, 3600, 10, time.Time{}); err != nil {
		t.Fatal(err)
	}
	session := "s-unbound"
	t.Setenv(acptest.SessionsEnv, session+"="+path)
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: strPtr(session)})
	if err != nil || got.PeerID == nil {
		t.Fatalf("adopt = %+v %v", got, err)
	}
	if *got.PeerID == string(other) {
		t.Fatalf("the adopt took %s, an unrelated offline peer's id", other)
	}
	if rows, _ := s.store.ListDeliveries(ctx, string(other), 5, time.Time{}); len(rows) != 1 {
		t.Fatalf("the other peer's inbox = %+v, want its mail kept", rows)
	}
	if rows, _ := s.store.ListDeliveries(ctx, *got.PeerID, 5, time.Time{}); len(rows) != 0 {
		t.Fatalf("the adopt's inbox = %+v, want none of the other peer's mail", rows)
	}
}

// A lost binding from before this release (no lost_by mark) whose close
// record is gone has an unknown history: its adopt is a fresh peer and the
// old id never comes back, though no retirement says it was closed (#1197
// review). Stranded mail expires; misdelivered mail cannot be taken back.
func TestAPreReleaseLostBindingAdoptsAsAFreshPeer(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend := proto.AgentAntigravity
	session, old := "s-unknown", "repow-dev-history"
	path, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(acptest.SessionsEnv, session+"="+path)
	source := service.ACPSourceURI(session)
	if _, err := s.store.UpsertObservation(ctx, state.Observation{
		PeerID: &old, Backend: string(backend), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Status: state.BindingLost, Metadata: map[string]any{"container": service.ACPInProcess, "circle": "dev", "ended": "acp_exited"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: strPtr(session)})
	if err != nil || got.PeerID == nil || *got.PeerID == old {
		t.Fatalf("adopt = %+v %v, want a fresh peer, not %s", got, err, old)
	}
	if p, ok := s.reg.GetPeer(proto.PeerID(old)); ok && p != nil {
		t.Fatalf("the old id is registered: %+v", p)
	}
}
