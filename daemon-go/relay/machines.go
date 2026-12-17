package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// Cross-machine requests (rfcs/cross-machine-circles.md). Outbound, the
// daemon asks the relay to forward a /remote/ request to another of the
// owner's machines. Inbound, the relay delivers remote_request frames, which
// run the daemon's remote handler in-process on a bounded pool.

const (
	remoteWorkers = 16
	remoteQueue   = 64
)

// ErrRelayDown means no relay connection is live; nothing was sent.
var ErrRelayDown = errors.New("relay not connected")

type machineResponse struct {
	status int
	body   []byte
	frame  map[string]any // the whole answer, for frames that are not HTTP-shaped
	err    error
}

type remoteMachineKey struct{}

// RemoteMachine is the machine a remote request came from, as named by the
// relay. It is empty for every request that did not arrive as remote_request.
func RemoteMachine(ctx context.Context) string {
	machine, _ := ctx.Value(remoteMachineKey{}).(string)
	return machine
}

// WithRemoteMachine marks ctx as a request from machine. The relay client
// sets it for remote_request frames; in-process callers and tests may too.
func WithRemoteMachine(ctx context.Context, machine string) context.Context {
	return context.WithValue(ctx, remoteMachineKey{}, machine)
}

// largeMachineBody is the body size past which a machine request is large:
// one at a time leaves this daemon (MachineRequest).
const largeMachineBody = 1 << 20

// MachineRequest sends one request to another machine and waits for its
// answer. A transport error after the frame left means the outcome is
// unknown; ErrRelayDown means it was never sent.
//
// A large body waits until the previous large one has its answer. The
// native relay holds every frame of an account in one isolate, and a
// burst of large frames arriving at once can reset it before its body
// budget can refuse them (#1507, #1533); only the sender can bound what
// arrives. Small requests never wait. A large one whose ctx ends while it
// waits was never sent, and returns ctx's error. One whose ctx ends after it
// left returns at once, but keeps its turn until the relay is done with it
// (roundTrip's settled): the relay never hears the cancellation, and still
// holds the body.
func (c *Client) MachineRequest(ctx context.Context, machine, method, path string, body []byte) (int, []byte, error) {
	var settled func()
	if len(body) > largeMachineBody {
		select {
		case c.large <- struct{}{}:
			var once sync.Once
			settled = func() { once.Do(func() { <-c.large }) }
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	}
	return c.machineFrame(ctx, map[string]any{"type": proto.RelayMachineRequest, "machine": machine, "method": method, "path": path, "body": base64.StdEncoding.EncodeToString(body)}, settled)
}

// Machines lists the owner's other online machines.
func (c *Client) Machines(ctx context.Context) ([]string, error) {
	status, body, err := c.machineFrame(ctx, map[string]any{"type": proto.RelayMachineList}, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("relay machine list returned %d", status)
	}
	var out struct {
		Machines []string `json:"machines"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out.Machines, nil
}

// machineList is the relay's answer to machine_list: the other online
// machines' ids, every online machine's descriptor, and home.
type machineList struct {
	Machines    []string         `json:"machines"`
	Descriptors []map[string]any `json:"descriptors"`
	HomeID      string           `json:"home_id"`
	HomeSeenAt  string           `json:"home_seen_at"`
}

func (c *Client) machineList(ctx context.Context) (machineList, error) {
	var out machineList
	status, body, err := c.machineFrame(ctx, map[string]any{"type": proto.RelayMachineList}, nil)
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, fmt.Errorf("relay machine list returned %d", status)
	}
	err = json.Unmarshal(body, &out)
	return out, err
}

// MachineDescriptors lists every online machine of the owner, this one
// included, as the relay describes them (rfcs/machines.md), the home
// machine's id and when home was last seen (RFC 3339, empty when unknown).
// A relay too old to send descriptors answers ids only.
func (c *Client) MachineDescriptors(ctx context.Context) (rows []map[string]any, homeID, seenAt string, err error) {
	out, err := c.machineList(ctx)
	if err != nil {
		return nil, "", "", err
	}
	if out.Descriptors == nil {
		for _, id := range out.Machines {
			out.Descriptors = append(out.Descriptors, map[string]any{"id": id, "kind": "daemon", "backends": []any{}, "capabilities": map[string]any{}})
		}
	}
	return out.Descriptors, out.HomeID, out.HomeSeenAt, nil
}

// HomeStatus is the relay's view of home: which machines are online (this
// one excluded), the home machine's id and when it was last seen.
func (c *Client) HomeStatus(ctx context.Context) (online []string, homeID, seenAt string, err error) {
	out, err := c.machineList(ctx)
	if err != nil {
		return nil, "", "", err
	}
	return out.Machines, out.HomeID, out.HomeSeenAt, nil
}

func (c *Client) machineFrame(ctx context.Context, frame map[string]any, settled func()) (int, []byte, error) {
	r, err := c.roundTrip(ctx, frame, settled)
	if err != nil {
		return 0, nil, err
	}
	return r.status, r.body, r.err
}

// roundTrip writes frame under a fresh id and waits for the relay's answer
// carrying that id (machine_response, push_result).
//
// settled, when not nil, is called once the frame is no longer in flight at
// the relay: it was never written, it was answered, or its connection is
// gone (failMachines). A caller whose ctx ends first still returns at once;
// settled then waits for one of those, or settleBackstop past a relay that
// never answers.
func (c *Client) roundTrip(ctx context.Context, frame map[string]any, settled func()) (machineResponse, error) {
	hold := settled != nil // keep the answer's place past this call if ctx ends first
	if !hold {
		settled = func() {}
	}
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	if session == nil {
		settled()
		return machineResponse{}, ErrRelayDown
	}
	id := machineID()
	frame["id"] = id
	ch := make(chan machineResponse, 1)
	session.machinesMu.Lock()
	session.machines[id] = ch
	session.machinesMu.Unlock()
	forget := func() {
		session.machinesMu.Lock()
		delete(session.machines, id)
		session.machinesMu.Unlock()
		settled()
	}
	waiting := false // the answer is still awaited after this call returns
	defer func() {
		if !waiting {
			forget()
		}
	}()
	if err := session.write(ctx, frame); err != nil {
		var tooBig *proto.FrameTooLargeError
		if errors.As(err, &tooBig) {
			return machineResponse{status: http.StatusRequestEntityTooLarge, body: []byte(`{"detail":"request is larger than the tunnel carries"}`)}, nil
		}
		return machineResponse{}, fmt.Errorf("relay write: %w", err)
	}
	select {
	case r := <-ch:
		return r, nil
	case <-ctx.Done():
		if !hold {
			return machineResponse{}, ctx.Err()
		}
		waiting = true
		go func() {
			t := time.NewTimer(settleBackstop)
			defer t.Stop()
			select {
			case <-ch:
			case <-t.C:
			}
			forget()
		}()
		return machineResponse{}, ctx.Err()
	}
}

// settleBackstop bounds how long a request whose caller gave up keeps its
// place: past the longest a relay waits for an answer (maxTunnelTimeout)
// with a margin. A relay answers or drops the link well before it.
const settleBackstop = maxTunnelTimeout + 10*time.Second

func (s *relaySession) deliverMachine(msg map[string]any) {
	s.machinesMu.Lock()
	ch := s.machines[stringField(msg, "id")]
	s.machinesMu.Unlock()
	if ch == nil {
		return
	}
	body, _ := base64.StdEncoding.DecodeString(stringField(msg, "body"))
	status, _ := msg["status"].(float64)
	select {
	case ch <- machineResponse{status: int(status), body: body, frame: msg}:
	default:
	}
}

// failMachines ends every outbound request when the connection drops.
func (s *relaySession) failMachines() {
	s.machinesMu.Lock()
	defer s.machinesMu.Unlock()
	for id, ch := range s.machines {
		select {
		case ch <- machineResponse{err: errors.New("relay connection lost")}:
		default:
		}
		delete(s.machines, id)
	}
}

// startWorkers runs one bounded pool for tunneled HTTP requests and one for
// remote_requests, both ending with the connection's ctx.
func (c *Client) startWorkers(ctx context.Context, session *relaySession) {
	for _, pool := range []struct {
		queue chan map[string]any
		serve func(context.Context, *relaySession, map[string]any)
	}{{session.httpWork, c.handleHTTPRequest}, {session.remoteWork, c.serveRemote}} {
		for range remoteWorkers {
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case msg := <-pool.queue:
						if ctx.Err() == nil {
							pool.serve(ctx, session, msg)
						}
					}
				}
			}()
		}
	}
}

// admit queues a request without blocking the read loop; a full queue is
// refused at once.
func (c *Client) admit(ctx context.Context, session *relaySession, queue chan map[string]any, msg map[string]any) {
	select {
	case queue <- msg:
	default:
		c.sendHTTPResponse(ctx, session, stringField(msg, "request_id"), http.StatusTooManyRequests, nil, []byte(`{"detail":"overloaded, not processed"}`))
	}
}

func (c *Client) serveRemote(ctx context.Context, session *relaySession, msg map[string]any) {
	reqID := stringField(msg, "request_id")
	deadline := time.UnixMilli(int64(numberField(msg, "deadline")))
	if c.remote == nil {
		c.sendHTTPResponse(ctx, session, reqID, http.StatusNotFound, nil, []byte(`{"detail":"remote requests not served"}`))
		return
	}
	// Work still queued past its deadline is discarded unrun: the source has
	// already given up, and its later read settles the request.
	if time.Now().After(deadline) {
		return
	}
	body, _ := base64.StdEncoding.DecodeString(stringField(msg, "body"))
	reqCtx, cancel := context.WithDeadline(WithRemoteMachine(ctx, stringField(msg, "from_machine")), deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, stringField(msg, "method"), "http://remote"+requestPath(msg), bytes.NewReader(body))
	if err != nil {
		c.sendHTTPResponse(ctx, session, reqID, http.StatusBadRequest, nil, []byte(err.Error()))
		return
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c.remote.ServeHTTP(w, req)
	c.sendHTTPResponse(ctx, session, reqID, w.Code, responseHeaders(w.Header()), w.Body.Bytes())
}

func numberField(msg map[string]any, key string) float64 {
	value, _ := msg[key].(float64)
	return value
}

func machineID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "m-" + hex.EncodeToString(b[:])
}
