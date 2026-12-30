package relay

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

// heldRelay is a fake relay that records each machine_request and answers
// one only when the test releases its path.
type heldRelay struct {
	mu      sync.Mutex
	seen    []string // paths, in arrival order
	release map[string]chan struct{}
}

func (h *heldRelay) arrived() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen...)
}

func (h *heldRelay) gate(path string) chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.release[path] == nil {
		h.release[path] = make(chan struct{})
	}
	return h.release[path]
}

func startHeldRelay(t *testing.T) (*Client, *heldRelay) {
	t.Helper()
	h := &heldRelay{release: map[string]chan struct{}{}}
	local := fakeLocal(t, func(w http.ResponseWriter, r *http.Request) {})
	relay, _ := startRelay(t, func(ctx context.Context, c *websocket.Conn) {
		c.SetReadLimit(8 << 20) // a large body is past the library's 32 KiB default
		var writeMu sync.Mutex
		for {
			var frame map[string]any
			if wsjson.Read(ctx, c, &frame) != nil {
				return
			}
			if frame["type"] != proto.RelayMachineRequest {
				continue
			}
			path, _ := frame["path"].(string)
			h.mu.Lock()
			h.seen = append(h.seen, path)
			h.mu.Unlock()
			go func(id any) {
				select {
				case <-h.gate(path):
				case <-ctx.Done():
					return
				}
				writeMu.Lock()
				defer writeMu.Unlock()
				_ = wsjson.Write(ctx, c, map[string]any{"type": proto.RelayMachineResponse, "id": id, "status": 200, "body": base64.StdEncoding.EncodeToString([]byte("ok"))})
			}(frame["id"])
		}
	})
	c := NewClient(wsURL(relay.URL), "rw_test", "d1", local.URL)
	c.Start(context.Background())
	t.Cleanup(c.Stop)
	for i := 0; i < 100 && !c.Status().Connected; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	return c, h
}

func waitArrived(t *testing.T, h *heldRelay, want []string) {
	t.Helper()
	for i := 0; i < 150; i++ {
		if got := h.arrived(); strings.Join(got, ",") == strings.Join(want, ",") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("relay saw %v, want %v", h.arrived(), want)
}

// TestOneLargeMachineRequestAtATime: a second large body waits until the
// first has its answer, a small one passes meanwhile, and a large one whose
// ctx ends while it waits is never sent (#1533).
func TestOneLargeMachineRequestAtATime(t *testing.T) {
	c, h := startHeldRelay(t)
	big := []byte(strings.Repeat("b", largeMachineBody+1))
	type result struct {
		status int
		err    error
	}
	call := func(path string, body []byte) chan result {
		out := make(chan result, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			status, _, err := c.MachineRequest(ctx, "other", http.MethodPost, path, body)
			out <- result{status, err}
		}()
		return out
	}

	first := call("/remote/big-1", big)
	waitArrived(t, h, []string{"/remote/big-1"})
	second := call("/remote/big-2", big)
	small := call("/remote/small", []byte("hi"))
	waitArrived(t, h, []string{"/remote/big-1", "/remote/small"})
	time.Sleep(100 * time.Millisecond)
	if got := h.arrived(); len(got) != 2 {
		t.Fatalf("a second large request left before the first was answered: %v", got)
	}

	// Its ctx ends while it waits: never sent.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := c.MachineRequest(ctx, "other", http.MethodPost, "/remote/big-gone", big); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a large request that ran out of time waiting: err %v", err)
	}

	close(h.gate("/remote/small"))
	if r := <-small; r.err != nil || r.status != 200 {
		t.Fatalf("small = %+v", r)
	}
	close(h.gate("/remote/big-1"))
	if r := <-first; r.err != nil || r.status != 200 {
		t.Fatalf("first = %+v", r)
	}
	waitArrived(t, h, []string{"/remote/big-1", "/remote/small", "/remote/big-2"})
	close(h.gate("/remote/big-2"))
	if r := <-second; r.err != nil || r.status != 200 {
		t.Fatalf("second = %+v", r)
	}
	for _, p := range h.arrived() {
		if p == "/remote/big-gone" {
			t.Fatal("the request that ran out of time waiting was sent")
		}
	}
}

// TestACancelledLargeRequestKeepsItsTurnUntilTheRelayAnswers: its caller
// returns at once, but the relay still holds the body, so the next large
// request leaves only after the relay answered the first (#1533, Codex).
func TestACancelledLargeRequestKeepsItsTurnUntilTheRelayAnswers(t *testing.T) {
	c, h := startHeldRelay(t)
	big := []byte(strings.Repeat("b", largeMachineBody+1))

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, _, err := c.MachineRequest(ctx, "other", http.MethodPost, "/remote/big-1", big)
		first <- err
	}()
	waitArrived(t, h, []string{"/remote/big-1"})
	cancel()
	select {
	case err := <-first:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("first: err %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the cancelled caller did not return")
	}

	second := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _, err := c.MachineRequest(ctx, "other", http.MethodPost, "/remote/big-2", big)
		second <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if got := h.arrived(); len(got) != 1 {
		t.Fatalf("the next large request left while the relay still held the first: %v", got)
	}
	close(h.gate("/remote/big-1")) // the relay answers the abandoned one
	waitArrived(t, h, []string{"/remote/big-1", "/remote/big-2"})
	close(h.gate("/remote/big-2"))
	if err := <-second; err != nil {
		t.Fatalf("second: %v", err)
	}
}
