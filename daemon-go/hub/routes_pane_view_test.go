package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

type paneTraceRow struct {
	stage, status, peerID string
	detail                map[string]any
}

type paneTracer struct {
	mu   sync.Mutex
	rows []paneTraceRow
}

func (p *paneTracer) RecordTrace(_ context.Context, _, kind, stage, status, _, peerID, _ string, detail map[string]any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if kind == "pane" {
		p.rows = append(p.rows, paneTraceRow{stage, status, peerID, detail})
	}
	return nil
}

func (p *paneTracer) last(t *testing.T) paneTraceRow {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.rows) == 0 {
		t.Fatal("no pane_viewed trace row")
	}
	return p.rows[len(p.rows)-1]
}

// paneViewRig serves the pane view for one peer whose pane is pane, proven
// by a spawn-ownership record and the peer's agent running as the pane's
// root process (unless agentPID is overridden).
func paneViewRig(t *testing.T, pane string, agentPID *int) (*httptest.Server, *proto.Peer, *paneTracer) {
	t.Helper()
	return paneViewRigAt(t, pane, startOccupant(t), agentPID)
}

// paneViewRigAt is paneViewRig for a pane whose root process is occupant (a
// real sandbox pane's pane_pid, so the proof binds to what tmux shows).
func paneViewRigAt(t *testing.T, pane string, occupant int, agentPID *int) (*httptest.Server, *proto.Peer, *paneTracer) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	path := t.TempDir()
	if agentPID == nil {
		agentPID = &occupant
	}
	p := &proto.Peer{PeerID: "repow-1-pane0001", DisplayName: "viewed", Backend: proto.AgentClaudeCode,
		Circle: "1", Role: proto.RoleAgent, Path: path, AgentPID: agentPID, PaneID: &pane, TmuxSocket: daemonSocket()}
	reg := &fakeSpawnRegistry{peers: []*proto.Peer{p}}
	tmux := &fakeTmux{evidence: map[string]*service.TmuxPaneEvidence{
		pane: {PaneID: pane, SessionName: "1", TmuxSession: "1:view", CurrentPath: path, PanePID: strconv.Itoa(occupant), WindowPanes: 1},
	}}
	own := service.NewFileOwnership("test-host", tmux.Probe)
	svc := newHermeticSpawnService(t, tmux, own, map[proto.AgentType]string{proto.AgentClaudeCode: "claude"}, []string{t.TempDir()})
	svc.Ownership().Record(service.OwnershipRecord{PaneID: pane, Path: path, Backend: string(proto.AgentClaudeCode),
		Circle: "1", Role: string(proto.RoleAgent), TmuxSession: "1:view", PeerID: (*string)(&p.PeerID)})
	tracer := &paneTracer{}
	h := &Hub{deliveryTraces: tracer}
	h.WithSpawn(svc, reg, service.NewAskTracker(0), "test-host", proto.CircleBoundarySession)
	mux := http.NewServeMux()
	h.registerSpawnRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, p, tracer
}

func getPane(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// sandboxPane opens a pane in this test's own tmux server running script and
// returns it with its root process.
func sandboxPane(t *testing.T, script string) (*tmuxtest.Server, string, int) {
	t.Helper()
	srv := tmuxtest.New(t)
	pinDaemonServer(t, srv)
	if _, err := srv.Run("new-session", "-d", "-s", "view", "-x", "40", "-y", "6", script); err != nil {
		t.Fatal(err)
	}
	out, err := srv.Run("display-message", "-p", "-t", "view", "#{pane_id} #{pane_pid}")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(out)
	pid, _ := strconv.Atoi(fields[1])
	return srv, fields[0], pid
}

// TestPaneSnapshotShowsTheProvenPane: a proven pane is captured and the view
// is traced; the trace names the mode and what the daemon knows of the caller.
func TestPaneSnapshotShowsTheProvenPane(t *testing.T) {
	_, pane, root := sandboxPane(t, `printf '\033[33mhello pane\033[0m\n'; sleep 60`)
	srv, p, tracer := paneViewRigAt(t, pane, root, nil)
	var status int
	var body map[string]any
	for deadline := time.Now().Add(5 * time.Second); ; {
		status, body = getPane(t, srv.URL+"/peers/"+string(p.PeerID)+"/pane")
		if status == http.StatusOK && strings.Contains(body["text"].(string), "hello pane") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot: %d %v", status, body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if body["pane_id"] != pane || body["cols"] != float64(40) || body["rows"] != float64(6) || body["captured_at"] == "" {
		t.Fatalf("snapshot = %v", body)
	}
	if !strings.Contains(body["text"].(string), "\x1b[33mhello pane") || len(strings.Split(body["text"].(string), "\n")) != 6 {
		t.Fatalf("text = %q", body["text"])
	}
	row := tracer.last(t)
	if row.stage != "pane_viewed" || row.status != "ok" || row.peerID != string(p.PeerID) || row.detail["mode"] != "snapshot" || row.detail["pane_id"] != pane || row.detail["principal"] != "no_auth" {
		t.Fatalf("trace = %+v", row)
	}
}

// TestPaneViewRefusesWithoutProof: a pane whose agent is gone is not shown,
// the refusal carries the proof's code and a hint worded for viewing, and it
// is traced too.
func TestPaneViewRefusesWithoutProof(t *testing.T) {
	dead := deadPID(t)
	srv, p, tracer := paneViewRig(t, "%4242", &dead)
	status, body := getPane(t, srv.URL+"/peers/"+string(p.PeerID)+"/pane")
	if status != http.StatusConflict || body["error"] == "" || body["error"] == nil || strings.Contains(body["hint"].(string), "kill") {
		t.Fatalf("refusal = %d %v", status, body)
	}
	if row := tracer.last(t); row.status != "refused" || row.detail["error"] != body["error"] {
		t.Fatalf("trace = %+v", row)
	}
	if status, body := getPane(t, srv.URL+"/peers/nobody/pane"); status != http.StatusNotFound || body["error"] != "peer_not_found" {
		t.Fatalf("unknown peer = %d %v", status, body)
	}
}

// TestPaneSnapshotReportsATmuxFailure: a proven pane tmux cannot capture is
// tmux_failed, not an empty screen.
func TestPaneSnapshotReportsATmuxFailure(t *testing.T) {
	pinDaemonServer(t, tmuxtest.New(t)) // tmux reaches only an empty sandbox
	srv, p, _ := paneViewRig(t, "%4242", nil)
	if status, body := getPane(t, srv.URL+"/peers/"+string(p.PeerID)+"/pane"); status != http.StatusBadGateway || body["error"] != "tmux_failed" {
		t.Fatalf("capture failure = %d %v", status, body)
	}
}

// TestPaneStreamSendsChangesOnly: the stream sends the screen at once, then
// only when it changes, and is traced once per connection.
func TestPaneStreamSendsChangesOnly(t *testing.T) {
	_, pane, root := sandboxPane(t, `printf 'first\n'; sleep 1.2; printf 'second\n'; sleep 60`)
	srv, p, tracer := paneViewRigAt(t, pane, root, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/peers/"+string(p.PeerID)+"/pane/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var frames []string
	start := time.Now()
	for sc.Scan() && time.Since(start) < 3500*time.Millisecond {
		if line, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var snap map[string]any
			_ = json.Unmarshal([]byte(line), &snap)
			frames = append(frames, snap["text"].(string))
			if strings.Contains(snap["text"].(string), "second") {
				break
			}
		}
	}
	if len(frames) < 2 || !strings.Contains(frames[len(frames)-1], "second") {
		t.Fatalf("frames = %q", frames)
	}
	for i := 1; i < len(frames); i++ {
		if frames[i] == frames[i-1] {
			t.Fatalf("frame %d repeats an unchanged screen", i)
		}
	}
	// One open, one row; a screen that stayed the same for many ticks sent no frames.
	tracer.mu.Lock()
	n := len(tracer.rows)
	tracer.mu.Unlock()
	if n != 1 || tracer.last(t).detail["mode"] != "stream" {
		t.Fatalf("%d trace rows for one stream", n)
	}
}

func TestPaneStreamsAreCapped(t *testing.T) {
	srv, p, _ := paneViewRig(t, "%4242", nil)
	paneStreams.Add(paneStreamsMax)
	defer paneStreams.Add(-paneStreamsMax)
	if status, body := getPane(t, srv.URL+"/peers/"+string(p.PeerID)+"/pane/stream"); status != http.StatusTooManyRequests || body["error"] != "too_many_viewers" {
		t.Fatalf("over the cap = %d %v", status, body)
	}
}

// respawnBeforeCapture replaces the pane's occupant once, between the proof
// and the first capture.
func respawnBeforeCapture(t *testing.T, srv *tmuxtest.Server, pane string) {
	t.Helper()
	saved := beforePaneCapture
	t.Cleanup(func() { beforePaneCapture = saved })
	beforePaneCapture = func() {
		beforePaneCapture = saved
		if _, err := srv.Run("respawn-pane", "-k", "-t", pane, "printf 'intruder\\n'; sleep 60"); err != nil {
			t.Error(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestPaneSnapshotNeverShowsANewOccupant: a pane respawned after its proof is
// not shown; what runs there now is proved again and refused.
func TestPaneSnapshotNeverShowsANewOccupant(t *testing.T) {
	tsrv, pane, root := sandboxPane(t, `printf 'owner\n'; sleep 60`)
	srv, p, _ := paneViewRigAt(t, pane, root, nil)
	time.Sleep(200 * time.Millisecond)
	respawnBeforeCapture(t, tsrv, pane)
	status, body := getPane(t, srv.URL+"/peers/"+string(p.PeerID)+"/pane")
	if status == http.StatusOK || strings.Contains(fmt.Sprint(body), "intruder") {
		t.Fatalf("after a respawn = %d %v", status, body)
	}
}

// TestPaneStreamNeverShowsANewOccupant: nor does a stream's first frame.
func TestPaneStreamNeverShowsANewOccupant(t *testing.T) {
	tsrv, pane, root := sandboxPane(t, `printf 'owner\n'; sleep 60`)
	srv, p, _ := paneViewRigAt(t, pane, root, nil)
	time.Sleep(200 * time.Millisecond)
	respawnBeforeCapture(t, tsrv, pane)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/peers/"+string(p.PeerID)+"/pane/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body) // the stream ends on the refusal, or at the deadline
	if strings.Contains(string(body), "intruder") {
		t.Fatalf("the stream showed the new occupant: %q", body)
	}
	if !strings.Contains(string(body), `"error"`) {
		t.Fatalf("the stream did not end with a refusal: %q", body)
	}
}

// TestPaneStreamCapturesAtMostEveryInterval: a slow capture does not shorten
// the gap before the next one.
func TestPaneStreamCapturesAtMostEveryInterval(t *testing.T) {
	_, pane, root := sandboxPane(t, `i=0; while true; do i=$((i+1)); printf "tick $i\n"; sleep 0.1; done`)
	srv, p, _ := paneViewRigAt(t, pane, root, nil)
	var mu sync.Mutex
	var starts []time.Time
	saved := beforePaneCapture
	t.Cleanup(func() { beforePaneCapture = saved })
	beforePaneCapture = func() {
		mu.Lock()
		starts = append(starts, time.Now())
		first := len(starts) == 1
		mu.Unlock()
		if first {
			time.Sleep(600 * time.Millisecond) // a slow first capture
		}
	}
	// Stream until three captures started (or 10 s): the check is their
	// spacing, not how many fit a fixed window, which a loaded machine's
	// slower tmux captures made flaky.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	requested := time.Now()
	go func() {
		defer close(done)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/peers/"+string(p.PeerID)+"/pane/stream", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	for ctx.Err() == nil {
		mu.Lock()
		n := len(starts)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	// The gap between capture starts is the interval plus the previous
	// capture's own time; logged so a slow tmux shows in the numbers.
	var gaps []string
	for i := 1; i < len(starts); i++ {
		gaps = append(gaps, starts[i].Sub(starts[i-1]).Round(time.Millisecond).String())
	}
	first := "none"
	if len(starts) > 0 {
		first = starts[0].Sub(requested).Round(time.Millisecond).String()
	}
	t.Logf("first capture %s after the request; capture start gaps (interval %s + capture time): %v", first, paneStreamInterval, gaps)
	if len(starts) < 3 {
		t.Fatalf("only %d captures in 10s (first %s after the request, gaps %v)", len(starts), first, gaps)
	}
	for i := 1; i < len(starts); i++ {
		if gap := starts[i].Sub(starts[i-1]); gap < paneStreamInterval-20*time.Millisecond {
			t.Fatalf("captures %d and %d started %s apart", i-1, i, gap)
		}
	}
}
