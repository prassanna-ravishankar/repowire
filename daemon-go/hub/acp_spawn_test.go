package hub

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
	reg, err := peer.NewRegistry(context.Background(), memStore{}, deadLive{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	reg.WithSessionIndex(store) // as main: a session's binding names its peer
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
	return &acpStack{h: h, reg: reg, store: store, plug: plug, root: root, exe: service.ShellQuote(exe), commands: commands}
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
	if !resp.OK || resp.PeerID == nil || resp.RegistrationState != "registered" || resp.SeedState != "delivered" || resp.TmuxSession != "" {
		t.Fatalf("spawn answered %+v", resp)
	}
	id := proto.PeerID(*resp.PeerID)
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

// A seed the transport could not take is reported, not called delivered: an
// ACP peer never connects a socket, so nothing would replay a queued one.
func TestAnAgySeedThatCouldNotBeDeliveredIsReported(t *testing.T) {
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
	if resp.SeedState != "undeliverable" || len(resp.Warnings) != 1 || !strings.Contains(resp.Warnings[0], "queued") {
		t.Fatalf("spawn answered %+v, want the seed reported undeliverable", resp)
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
	if err != nil || res.DeliveryState != "delivered" {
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
	resp, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-outside"})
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
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-outside"}); status(err) != 409 {
		t.Fatalf("a second adopt of a live peer's conversation: %v", err)
	}
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-nope"}); status(err) != 404 {
		t.Fatalf("an unknown id: %v", err)
	}
	other := filepath.Join(s.root, "other")
	_ = os.MkdirAll(other, 0o755)
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: other, Backend: &backend, Circle: "dev", SessionID: "s-outside-2"}); status(err) != 404 {
		t.Fatalf("an id the agent lists nowhere: %v", err)
	}
	t.Setenv(acptest.SessionsEnv, "s-elsewhere="+s.root)
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: other, Backend: &backend, Circle: "dev", SessionID: "s-elsewhere"}); status(err) != 422 || !strings.Contains(err.Error(), s.root) {
		t.Fatalf("another directory: %v", err)
	}
	claude := proto.AgentClaudeCode
	if _, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &claude, Circle: "dev", SessionID: "x"}); status(err) != 422 || code(err) != "session_id_unsupported" {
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
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-again"})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, "s-again", nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	away, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "said-while-away", BypassCircle: true})
	if err != nil || !away.Queued() {
		t.Fatalf("notify while away: %+v %v", away, err)
	}
	_, err = s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "ops", SessionID: "s-again"})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != 409 || se.Detail.(map[string]any)["error"] != "session_circle_mismatch" {
		t.Fatalf("re-adopt in another circle: %v", err)
	}
	again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-again"})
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
			first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-closed"})
			if err != nil || first.PeerID == nil {
				t.Fatalf("adopt: %+v %v", first, err)
			}
			id := proto.PeerID(*first.PeerID)
			s.prompt(t, id, "exit")
			eventually(t, func() bool {
				b, _ := s.store.GetByRuntimeSession(ctx, "s-closed", nil, nil)
				return b != nil && b.Status == state.BindingLost
			})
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
			_, err = s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "ops", SessionID: "s-closed"})
			var se *service.SpawnError
			if !errors.As(err, &se) || se.Status != 409 || se.Detail.(map[string]any)["error"] != "session_circle_mismatch" {
				t.Fatalf("adopt in another circle after the close: %v", err)
			}
			again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-closed"})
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
	_, err = s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "ops", SessionID: session})
	var se *service.SpawnError
	if !errors.As(err, &se) || se.Status != 409 || !strings.Contains(fmt.Sprint(se.Detail), "closed peer") {
		t.Fatalf("adopt in another circle = %v, want 409 naming the closed peer", err)
	}
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: session})
	if err != nil || got.PeerID == nil || *got.PeerID == old {
		t.Fatalf("adopt = %+v %v, want a new peer, not %s", got, err, old)
	}
}

// A conversation whose peer was closed before this release (its binding left
// lost, the close known only by its retirement record) is archived on its
// next adopt: a new peer, never the closed id (#1298 review).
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
	if err := s.store.Retire(ctx, proto.PeerID(old), time.Now().UTC(), true); err != nil {
		t.Fatal(err)
	}
	got, err := s.h.spawnPeer(ctx, SpawnRequest{Path: path, Backend: &backend, Circle: "dev", SessionID: session})
	if err != nil || got.PeerID == nil || *got.PeerID == old {
		t.Fatalf("adopt = %+v %v, want a new peer, not %s", got, err, old)
	}
	if b, _ := s.store.GetByRuntimeSession(ctx, session, nil, nil); b == nil || b.PeerID == nil || *b.PeerID != *got.PeerID || b.Status != state.BindingActive {
		t.Fatalf("binding after the adopt = %+v, want the new peer's", b)
	}
}

// A re-adopted peer takes all its queued mail, more than one replay page and
// more than its prompt queue holds: the rest goes as the queue drains
// (#1298 review).
func TestAReAdoptedPeerTakesAllItsQueuedMail(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	s.h.ask.delivery.WithQueueConfig(86400, 100)
	backend := proto.AgentAntigravity
	t.Setenv(acptest.SessionsEnv, "s-backlog="+s.root)
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-backlog"})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, "s-backlog", nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	const backlog = 70 // over a replay page (50) and the prompt queue (64)
	for i := 0; i < backlog; i++ {
		res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: fmt.Sprintf("away %d", i), BypassCircle: true})
		if err != nil || !res.Queued() {
			t.Fatalf("notify %d: %+v %v", i, res, err)
		}
	}
	opening := "OPENING-4471"
	again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-backlog", Message: &opening})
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
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: dir, Backend: &backend, Circle: "dev", SessionID: "s-case"})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, "s-case", nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: other, Backend: &backend, Circle: "dev", SessionID: "s-case"})
	if err != nil || again.PeerID == nil {
		t.Fatalf("re-adopt as %s: %+v %v", other, again, err)
	}
	if proto.PeerID(*again.PeerID) != id {
		t.Fatalf("re-adopt as %s made %s, want the lost peer %s back", other, *again.PeerID, id)
	}
}

// loseAgyPeer adopts session for a fresh peer and lets its agent exit, so
// mail to the peer queues until it is adopted again.
func (s *acpStack) loseAgyPeer(t *testing.T, session string) proto.PeerID {
	t.Helper()
	ctx := context.Background()
	backend := proto.AgentAntigravity
	t.Setenv(acptest.SessionsEnv, session+"="+s.root)
	first, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: session})
	if err != nil || first.PeerID == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	id := proto.PeerID(*first.PeerID)
	s.prompt(t, id, "exit")
	eventually(t, func() bool {
		b, _ := s.store.GetByRuntimeSession(ctx, session, nil, nil)
		return b != nil && b.Status == state.BindingLost
	})
	return id
}

// userTurnWith waits for a user turn of id containing text.
func (s *acpStack) userTurnWith(t *testing.T, id proto.PeerID, text string) {
	t.Helper()
	eventually(t, func() bool {
		for _, e := range s.reg.GetEvents() {
			if e["type"] == "chat_turn" && e["peer_id"] == string(id) && e["role"] == "user" && strings.Contains(fmt.Sprint(e["text"]), text) {
				return true
			}
		}
		return false
	})
}

// A page of queued copies of asks that settled meanwhile hands the agent
// nothing, so no turn calls back: the replay goes on to the next page
// itself (#1298 review).
func TestAReplayGoesPastAPageOfSettledAsks(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	s.h.ask.delivery.WithQueueConfig(86400, 100)
	id := s.loseAgyPeer(t, "s-settled")
	for i := 0; i < 55; i++ { // over a page: asks the tracker no longer holds
		cid := fmt.Sprintf("ask-gone-%d", i)
		if _, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, FromPeerName: "orchestrator", ToPeerName: "agy", CorrelationID: &cid, Text: "settled", Attachments: []map[string]any{}}, 86400, 100, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "LIVE-AFTER-SETTLED", BypassCircle: true}); err != nil || !res.Queued() {
		t.Fatalf("notify: %+v %v", res, err)
	}
	backend := proto.AgentAntigravity
	if again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-settled"}); err != nil || again.PeerID == nil || proto.PeerID(*again.PeerID) != id {
		t.Fatalf("re-adopt: %+v %v", again, err)
	}
	s.userTurnWith(t, id, "LIVE-AFTER-SETTLED")
}

// An opening message queued behind mail the first replay could not hand
// over is not left waiting for an unrelated turn: queueing it replays
// (#1298 review).
func TestAQueuedOpeningMessageIsReplayedAtOnce(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.loseAgyPeer(t, "s-kick")
	if res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "WAITING-MAIL", BypassCircle: true}); err != nil || !res.Queued() {
		t.Fatalf("notify: %+v %v", res, err)
	}
	var calls atomic.Int32
	s.h.replayGateOverride = func(context.Context, proto.PeerID, string) bool {
		return calls.Add(1) == 1 // the adopt's own replay stops at once
	}
	backend := proto.AgentAntigravity
	opening := "OPENING-KICK"
	again, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", SessionID: "s-kick", Message: &opening})
	if err != nil || again.SeedState != "queued" {
		t.Fatalf("re-adopt: %+v %v", again, err)
	}
	s.userTurnWith(t, id, "WAITING-MAIL")
	s.userTurnWith(t, id, opening)
}
