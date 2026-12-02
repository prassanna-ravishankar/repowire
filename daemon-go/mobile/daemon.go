// Package mobile bridges Telegram and Slack to a local Repowire daemon.
package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/proto"
)

type DaemonPeer struct {
	baseURL  string
	auth     string
	path     string
	circle   string
	http     *http.Client
	identity sync.RWMutex
	name     string
	peerID   string

	// capabilities are declared on connect (Telegram declares inbox_surface).
	capabilities []string

	// connMu guards conn, the live daemon socket, so receipts written from a
	// worker never interleave with the read loop's pongs.
	connMu sync.Mutex
	conn   *websocket.Conn

	// holdTimer sends surface_release when the daemon's quiet window for
	// this surface ends (#476). Armed only while the daemon holds items for
	// it: the bridge keeps the timer, so the daemon needs none.
	holdMu    sync.Mutex
	holdTimer *time.Timer
}

// ErrNotConnected is returned by Write while the daemon socket is down.
var ErrNotConnected = errors.New("mobile: daemon socket not connected")

func NewDaemonPeer(baseURL, auth, name, path, circle string) *DaemonPeer {
	return &DaemonPeer{
		baseURL: strings.TrimRight(baseURL, "/"), auth: auth, name: name,
		path: path, circle: circle, http: &http.Client{Timeout: 20 * time.Second},
	}
}

func (p *DaemonPeer) Name() string {
	p.identity.RLock()
	defer p.identity.RUnlock()
	return p.name
}

func (p *DaemonPeer) PeerID() string {
	p.identity.RLock()
	defer p.identity.RUnlock()
	return p.peerID
}

func (p *DaemonPeer) setIdentity(name, peerID string) {
	p.identity.Lock()
	if name != "" {
		p.name = name
	}
	if peerID != "" {
		p.peerID = peerID
	}
	p.identity.Unlock()
}

func (p *DaemonPeer) wsURL() string {
	u, _ := url.Parse(p.baseURL)
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/ws"
	return u.String()
}

func (p *DaemonPeer) Run(ctx context.Context, onMessage func(context.Context, map[string]any) error) error {
	backoff := time.Second
	for ctx.Err() == nil {
		connected, err := p.runOnce(ctx, onMessage)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = time.Second
		}
		if err != nil {
			fmt.Printf("mobile: daemon connection lost: %v; reconnecting in %s\n", err, backoff)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
	return nil
}

func (p *DaemonPeer) runOnce(ctx context.Context, onMessage func(context.Context, map[string]any) error) (bool, error) {
	conn, _, err := websocket.Dial(ctx, p.wsURL(), nil)
	if err != nil {
		return false, err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(proto.FrameReadLimit)
	connect := map[string]any{
		"type": "connect", "display_name": p.Name(), "circle": p.circle,
		"backend": "claude-code", "role": "service", "path": p.path,
	}
	if len(p.capabilities) > 0 {
		connect["capabilities"] = p.capabilities
	}
	if p.auth != "" {
		connect["auth_token"] = p.auth
	}
	if peerID := p.PeerID(); peerID != "" {
		connect["peer_id"] = peerID
	}
	if err := wsjson.Write(ctx, conn, connect); err != nil {
		return false, err
	}
	var connected map[string]any
	if err := wsjson.Read(ctx, conn, &connected); err != nil {
		return false, err
	}
	if connected["type"] != "connected" {
		return false, fmt.Errorf("daemon rejected connection: %v", connected)
	}
	p.setIdentity(textField(connected, "display_name"), textField(connected, "session_id"))
	p.setConn(conn)
	defer p.setConn(nil)
	for {
		var message map[string]any
		if err := wsjson.Read(ctx, conn, &message); err != nil {
			return true, err
		}
		if message["type"] == "ping" {
			if err := p.Write(ctx, map[string]string{"type": "pong"}); err != nil {
				return true, err
			}
			continue
		}
		if message["type"] == "surface_hold" {
			p.armRelease(ctx, textField(message, "release_at"))
			continue
		}
		if err := onMessage(ctx, message); err != nil {
			fmt.Printf("mobile: delivery failed: %v\n", err)
		}
	}
}

// armRelease (re)arms the one release timer for releaseAt, an RFC 3339
// instant; one already past fires at once. The daemon re-checks its own
// window on surface_release, so an early or duplicate one is harmless, and a
// lost one is covered by the next item or reconnect.
func (p *DaemonPeer) armRelease(ctx context.Context, releaseAt string) {
	at, err := time.Parse(time.RFC3339, releaseAt)
	if err != nil {
		fmt.Printf("mobile: surface_hold with an unreadable release_at; waiting for the next item or reconnect\n")
		return
	}
	p.holdMu.Lock()
	defer p.holdMu.Unlock()
	if p.holdTimer != nil {
		p.holdTimer.Stop()
	}
	p.holdTimer = time.AfterFunc(max(time.Until(at), 0), func() {
		if ctx.Err() != nil {
			return
		}
		if err := p.Write(ctx, map[string]string{"type": "surface_release"}); err != nil {
			fmt.Printf("mobile: surface_release: %v; the next reconnect releases instead\n", err)
		}
	})
}

func (p *DaemonPeer) setConn(conn *websocket.Conn) {
	p.connMu.Lock()
	p.conn = conn
	p.connMu.Unlock()
}

// Write sends one frame on the live daemon socket.
func (p *DaemonPeer) Write(ctx context.Context, frame any) error {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	if p.conn == nil {
		return ErrNotConnected
	}
	return wsjson.Write(ctx, p.conn, frame)
}

func (p *DaemonPeer) JSON(ctx context.Context, method, path string, input, output any) (*http.Response, error) {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.auth != "" {
		req.Header.Set("Authorization", "Bearer "+p.auth)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if output != nil {
		if err := json.NewDecoder(resp.Body).Decode(output); err != nil && resp.StatusCode < 300 {
			return resp, err
		}
	}
	return resp, nil
}

// Conversation posts the human's message to POST /conversation, the front
// door every surface shares (#740): a send (to the orchestrator unless to
// names a peer), a reply, or a forward. result holds the daemon's answer,
// its error body included; a transport error is err.
func (p *DaemonPeer) Conversation(ctx context.Context, payload map[string]any) (map[string]any, *http.Response, error) {
	var result map[string]any
	resp, err := p.JSON(ctx, http.MethodPost, "/conversation", payload, &result)
	return result, resp, err
}

func (p *DaemonPeer) Send(ctx context.Context, target, message, mode string, attachments []map[string]any) (map[string]any, error) {
	return p.SendFrom(ctx, target, message, mode, attachments, nil)
}

// SendFrom is Send with the surface message the human typed it in, so the
// recipient's reply can thread back to it (asks only).
func (p *DaemonPeer) SendFrom(ctx context.Context, target, message, mode string, attachments []map[string]any, origin map[string]any) (map[string]any, error) {
	payload := map[string]any{"from_peer": p.Name(), "to_peer": target, "text": message}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	if origin != nil && mode == "ask" {
		payload["origin"] = origin
	}
	var result map[string]any
	resp, err := p.JSON(ctx, http.MethodPost, "/"+mode, payload, &result)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return result, &DaemonError{Status: resp.StatusCode, StatusText: resp.Status, Detail: textField(result, "detail")}
	}
	return result, nil
}

// DaemonError is the daemon refusing a send, with its HTTP status and detail.
type DaemonError struct {
	Status     int
	StatusText string
	Detail     string
}

func (e *DaemonError) Error() string {
	return fmt.Sprintf("daemon returned %s: %s", e.StatusText, e.Detail)
}

// TooLong reports the daemon's detail when it refused a message for its
// length (413, rfcs/text-limits.md). Sending it again cannot help; the human
// has to split it or attach the rest.
func TooLong(err error) (string, bool) {
	var de *DaemonError
	if errors.As(err, &de) && de.Status == http.StatusRequestEntityTooLarge {
		return de.Detail, true
	}
	return "", false
}

func (p *DaemonPeer) UploadAttachment(ctx context.Context, filename, contentType string, content []byte) (map[string]any, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(content); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/attachments", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if p.auth != "" {
		req.Header.Set("Authorization", "Bearer "+p.auth)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upload attachment: %s", resp.Status)
	}
	if contentType != "" && result["content_type"] == nil {
		result["content_type"] = contentType
	}
	return result, nil
}

func (p *DaemonPeer) DownloadAttachment(ctx context.Context, id string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/attachments/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	if p.auth != "" {
		req.Header.Set("Authorization", "Bearer "+p.auth)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download attachment: %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

func (p *DaemonPeer) Peers(ctx context.Context) ([]map[string]any, error) {
	var result struct {
		Peers []map[string]any `json:"peers"`
	}
	resp, err := p.JSON(ctx, http.MethodGet, "/peers", nil, &result)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("list peers: %s", resp.Status)
	}
	return result.Peers, nil
}

func (p *DaemonPeer) ActivePeers(ctx context.Context) ([]map[string]any, error) {
	peers, err := p.Peers(ctx)
	if err != nil {
		return nil, err
	}
	selfName, selfID := p.Name(), p.PeerID()
	active := make([]map[string]any, 0, len(peers))
	for _, peer := range peers {
		status := textField(peer, "status")
		if status != "online" && status != "busy" {
			continue
		}
		if textField(peer, "peer_id") == selfID || textField(peer, "display_name") == selfName {
			continue
		}
		active = append(active, peer)
	}
	return active, nil
}

func (p *DaemonPeer) DefaultTarget(ctx context.Context) string {
	target, _ := p.DefaultTargetInfo(ctx)
	return target
}

// DefaultTargetInfo returns the canonical routing address and the human-facing
// display name separately. Mobile UIs route by peer_id but must never leak that
// internal identity into buttons or conversation copy.
//
// The orchestrator is the peer whose role says so. A name starting
// "orchestrator-" is only a fallback when no peer has the role: other peers
// can carry that prefix (a Codex thread started in the orchestrator's folder
// is "orchestrator-codex"), and /peers comes back in no fixed order, so
// matching either in one pass picked between them at random.
func (p *DaemonPeer) DefaultTargetInfo(ctx context.Context) (string, string) {
	peers, err := p.ActivePeers(ctx)
	if err != nil {
		return "", ""
	}
	for _, match := range []func(map[string]any) bool{
		func(peer map[string]any) bool { return textField(peer, "role") == "orchestrator" },
		func(peer map[string]any) bool {
			return strings.HasPrefix(textField(peer, "display_name"), "orchestrator-")
		},
	} {
		for _, peer := range peers {
			if match(peer) {
				return peerTarget(peer), textField(peer, "display_name")
			}
		}
	}
	return "", ""
}

func runTogether(ctx context.Context, first, second func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 2)
	go func() { done <- first(ctx) }()
	go func() { done <- second(ctx) }()
	err := <-done
	cancel()
	<-done
	return err
}

func textField(value map[string]any, key string) string {
	text, _ := value[key].(string)
	return text
}

func peerTarget(peer map[string]any) string {
	if id := textField(peer, "peer_id"); id != "" {
		return id
	}
	return textField(peer, "display_name")
}

func parseTargeted(text string, slash bool) (mode, target, message string, ok bool) {
	// There is no ask/notify choice where the human types (#762 item 3): a
	// message is a send, addressed with a leading @name.
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "@") {
		parts := strings.SplitN(trimmed, " ", 2)
		if len(parts) == 2 {
			return "ask", strings.TrimPrefix(parts[0], "@"), strings.TrimSpace(parts[1]), true
		}
	}
	return "", "", "", false
}
