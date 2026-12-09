package relay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func noJitter() time.Duration { return 0 }

func restartErr() error {
	return websocket.CloseError{Code: websocket.StatusServiceRestart, Reason: "relay restarting"}
}

func TestReconnectPolicyAfterARestart(t *testing.T) {
	p := reconnectPolicy{backoff: initialBackoff}
	now := time.Now()
	if d := p.next(restartErr(), true, now, noJitter); d != 0 {
		t.Fatalf("first redial after 1012 waits %s, want at once", d)
	}
	// Every kind of failure inside the window retries after a second.
	for i, err := range []error{errors.New("503"), errors.New("EOF"), errors.New("connection refused"), errors.New("i/o timeout")} {
		if d := p.next(err, false, now.Add(time.Duration(i+1)*time.Second), noJitter); d != time.Second {
			t.Fatalf("failure %d inside the window waits %s, want 1s", i, d)
		}
	}
	// A short-lived reconnect (to the draining pod) does not reset the window.
	if d := p.next(errors.New("EOF"), true, now.Add(10*time.Second), noJitter); d != time.Second {
		t.Fatalf("after a short reconnect inside the window: %s, want 1s", d)
	}
	// Nor does a second 1012 inside it: the window still ends 60s after the first.
	if d := p.next(restartErr(), true, now.Add(20*time.Second), noJitter); d != 0 {
		t.Fatalf("redial after a second 1012 waits %s, want at once", d)
	}
	if !p.restartUntil.Equal(now.Add(restartWindow)) {
		t.Fatalf("a second 1012 moved the window to %s", p.restartUntil.Sub(now))
	}
	// After the window the usual doubling backoff resumes.
	late := now.Add(restartWindow + time.Second)
	var got []time.Duration
	for i := range 3 {
		got = append(got, p.next(errors.New("down"), false, late.Add(time.Duration(i)*time.Second), noJitter))
	}
	if got[0] != initialBackoff || got[1] != 2*initialBackoff || got[2] != 4*initialBackoff {
		t.Fatalf("backoff after the window = %v", got)
	}
	// A 1012 after the window has ended opens a new one.
	if p.next(restartErr(), true, late.Add(10*time.Second), noJitter); !p.restartUntil.Equal(late.Add(10*time.Second + restartWindow)) {
		t.Fatal("a 1012 after the window did not open a new one")
	}
}

func TestReconnectPolicyWithoutARestartIsUnchanged(t *testing.T) {
	p := reconnectPolicy{backoff: initialBackoff}
	now := time.Now()
	if d := p.next(errors.New("EOF"), true, now, noJitter); d != initialBackoff {
		t.Fatalf("after a live connection: %s", d)
	}
	if d := p.next(errors.New("503"), false, now, noJitter); d != initialBackoff {
		t.Fatalf("first failed dial: %s", d)
	}
	if d := p.next(errors.New("503"), false, now, noJitter); d != 2*initialBackoff {
		t.Fatalf("second failed dial: %s", d)
	}
}

// TestDaemonReconnectsQuicklyAfterARelayRestart: a relay that closes the
// tunnel with 1012 sees the daemon back within about a second.
func TestDaemonReconnectsQuicklyAfterARelayRestart(t *testing.T) {
	var connects atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		if connects.Add(1) == 1 {
			_ = c.Close(websocket.StatusServiceRestart, "relay restarting")
			return
		}
		<-r.Context().Done()
	}))
	t.Cleanup(relay.Close)
	c := NewClient("ws"+strings.TrimPrefix(relay.URL, "http"), "rw_test", "d1", "http://127.0.0.1:1")
	start := time.Now()
	c.Start(context.Background())
	t.Cleanup(c.Stop)
	for connects.Load() < 2 {
		if time.Since(start) > 3*time.Second {
			t.Fatalf("daemon did not reconnect after 1012 within 3s (connects=%d)", connects.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("reconnect after 1012 took %s", took)
	}
}

// While dials get a 5xx (the load balancer is up, its backend is coming
// back) the backoff stops at 10s; other failures still reach 30s.
func TestReconnectPolicyCapsA5xxDialAt10s(t *testing.T) {
	now := time.Now()
	unavailable := dialStatusError{status: http.StatusServiceUnavailable, err: errors.New("expected handshake response status code 101 but got 503")}
	p := reconnectPolicy{backoff: initialBackoff}
	var got []time.Duration
	for range 7 {
		got = append(got, p.next(unavailable, false, now, noJitter))
	}
	want := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("5xx backoff = %v, want %v", got, want)
		}
	}
	// A backoff grown on other failures drops to the cap at the first 5xx.
	p = reconnectPolicy{backoff: initialBackoff}
	for range 6 {
		p.next(errors.New("connection refused"), false, now, noJitter)
	}
	if d := p.next(errors.New("connection refused"), false, now, noJitter); d != maxBackoff {
		t.Fatalf("other failures reach %s, want %s", d, maxBackoff)
	}
	if d := p.next(unavailable, false, now, noJitter); d != unavailableBackoff {
		t.Fatalf("first 5xx after a long backoff waits %s, want %s", d, unavailableBackoff)
	}
	// A 4xx is not the relay coming back.
	if relayUnavailable(dialStatusError{status: http.StatusForbidden, err: errors.New("403")}) {
		t.Fatal("a 403 counted as unavailable")
	}
}

// A dial the relay's side answers with a 503 is reported with its status,
// and its message is the dial's own.
func TestADial503IsReportedAsUnavailable(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unconditional drop overload", http.StatusServiceUnavailable)
	}))
	t.Cleanup(relay.Close)
	c := NewClient("ws"+strings.TrimPrefix(relay.URL, "http"), "rw_test", "d1", "http://127.0.0.1:1")
	connected, err := c.connectAndServe(context.Background())
	if connected || !relayUnavailable(err) || !strings.Contains(err.Error(), "503") {
		t.Fatalf("connected=%v err=%v", connected, err)
	}
}
