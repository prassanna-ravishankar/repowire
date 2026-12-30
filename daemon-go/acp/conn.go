// Package acp is a client for the Agent Client Protocol: JSON-RPC 2.0 over
// newline-delimited stdio to a coding agent (agentclientprotocol.com). It
// knows the protocol and the agent's process, and nothing about the mesh: a
// transport plug in service decides what a prompt or a permission means.
package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// Error codes the client acts on.
const (
	CodeAuthRequired   = -32000
	CodeMethodNotFound = -32601
)

// Error is a JSON-RPC error answer.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("acp: %s (%d)", e.Message, e.Code) }

// IsAuthRequired reports whether err is the agent's auth_required answer:
// the user has to sign in to the agent before it can start a session.
func IsAuthRequired(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == CodeAuthRequired
}

// ErrClosed is returned for a call the connection ended under.
var ErrClosed = errors.New("acp: connection closed")

type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// requestFunc handles one request from the agent. It runs in its own
// goroutine, so a slow answer never stalls the stream, and reply may be
// called from anywhere; only its first call is sent.
type requestFunc func(ctx context.Context, method string, params json.RawMessage, reply func(result any, err *Error))

// conn is one JSON-RPC connection. Notifications from the agent are handled
// in order on the reader goroutine, so every update of a turn is seen before
// the answer that ends it.
type conn struct {
	w       io.Writer
	writeMu sync.Mutex
	nextID  atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan envelope
	err     error
	done    chan struct{}

	ctx    context.Context // cancelled when the connection ends
	cancel context.CancelFunc

	onNotify  func(method string, params json.RawMessage)
	onRequest requestFunc
}

func newConn(r io.Reader, w io.Writer, onNotify func(string, json.RawMessage), onRequest requestFunc) *conn {
	ctx, cancel := context.WithCancel(context.Background())
	c := &conn{w: w, pending: map[int64]chan envelope{}, done: make(chan struct{}), ctx: ctx, cancel: cancel, onNotify: onNotify, onRequest: onRequest}
	go c.read(r)
	return c
}

// call sends a request and waits for its answer, decoding the result into
// result when it is non-nil.
func (c *conn) call(ctx context.Context, method string, params, result any) error {
	return c.callWritten(ctx, method, params, result, nil)
}

// callWritten is call that reports, as soon as it is known, whether the
// request was written: written false means the agent never got it.
func (c *conn) callWritten(ctx context.Context, method string, params, result any, written func(bool)) error {
	id := c.nextID.Add(1)
	ch := make(chan envelope, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	err := c.write(envelope{JSONRPC: "2.0", ID: json.RawMessage(fmt.Sprint(id)), Method: method, Params: marshal(params)})
	if written != nil {
		written(err == nil)
	}
	if err != nil {
		return err
	}
	select {
	case answer := <-ch:
		if answer.Error != nil {
			return answer.Error
		}
		if result != nil && len(answer.Result) > 0 {
			return json.Unmarshal(answer.Result, result)
		}
		return nil
	case <-c.done:
		return c.closedErr()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// notify sends a notification, which has no answer.
func (c *conn) notify(method string, params any) error {
	return c.write(envelope{JSONRPC: "2.0", Method: method, Params: marshal(params)})
}

func (c *conn) write(e envelope) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return c.closedErr()
	default:
	}
	_, err = c.w.Write(append(line, '\n'))
	return err
}

func (c *conn) read(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16<<20)
	for scanner.Scan() {
		var e envelope
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			continue // not a JSON-RPC line (a stray log line): skip it
		}
		switch {
		case e.Method != "" && len(e.ID) > 0 && string(e.ID) != "null":
			c.request(e)
		case e.Method != "":
			if c.onNotify != nil {
				c.onNotify(e.Method, e.Params)
			}
		default:
			var id int64
			if json.Unmarshal(e.ID, &id) != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			c.mu.Unlock()
			if ch != nil {
				ch <- e
			}
		}
	}
	c.mu.Lock()
	c.err = scanner.Err() // nil at a plain end: closedErr says ErrClosed
	c.mu.Unlock()
	c.cancel()
	close(c.done)
}

func (c *conn) request(e envelope) {
	var once sync.Once
	reply := func(result any, rpcErr *Error) {
		once.Do(func() {
			answer := envelope{JSONRPC: "2.0", ID: e.ID, Error: rpcErr}
			if rpcErr == nil {
				answer.Result = marshal(result)
				if answer.Result == nil {
					answer.Result = json.RawMessage("{}")
				}
			}
			_ = c.write(answer)
		})
	}
	if c.onRequest == nil {
		reply(nil, &Error{Code: CodeMethodNotFound, Message: "method not supported"})
		return
	}
	go c.onRequest(c.ctx, e.Method, e.Params, reply)
}

// closedErr is ErrClosed, wrapping the read error that ended the stream if
// there was one, so a caller can always tell a gone agent with errors.Is.
func (c *conn) closedErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return fmt.Errorf("%w: %w", ErrClosed, c.err)
	}
	return ErrClosed
}

func marshal(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}
