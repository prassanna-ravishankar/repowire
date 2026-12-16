package mobile

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The echo: a bridge shows the human's own sends from other surfaces (the
// app, the web, the CLI) in its chat, muted, so the chat reads as the whole
// Direct thread, and keeps each echo's state line current as the send is
// answered. It is built on what every client reads: conversation_item events
// on /events/stream (from_role, surface, state) and the item from
// GET /conversation. A send is never echoed to the surface it came from. The
// echo is recorded as the item's rendering there (POST /inbox/{id}/rendered),
// so a reply to it continues the send's thread, and a restart finds it again.

// echoSend is one of the human's sends as an echo shows it.
type echoSend struct {
	ID, Peer, Label, Text, State, Surface string
	// Warning is the send's delivery caveat (an uncertain cross-machine
	// delivery: do not resend), "" when there is none (#1435).
	Warning string
}

// echoNeeded reports whether a conversation_item event is the human's own
// send from a surface other than self: the only events a bridge echoes.
func echoNeeded(event map[string]any, self string) bool {
	if textField(event, "type") != "conversation_item" || textField(event, "from_role") != "human" {
		return false
	}
	return textField(event, "surface") != self
}

// sendStateWords are the words under the human's own sends, as the app and
// the web show them.
func sendStateWords(state string) string {
	switch state {
	case "open":
		return "waiting for a reply"
	case "failed":
		return "not delivered"
	case "":
		return ""
	}
	return state
}

// surfaceWords names where a send was written, for "You (from the app)".
func surfaceWords(surface string) string {
	switch surface {
	case "app", "ios":
		return "the app"
	case "web", "dashboard":
		return "the web"
	case "cli":
		return "the CLI"
	case "slack":
		return "Slack"
	case "telegram":
		return "Telegram"
	case "":
		return ""
	}
	return surface
}

// echoCaveat marks an echo whose delivery to another machine is uncertain
// (#1435): short, in the state line, with the full warning in the dashboard.
const echoCaveat = "⚠️ may not have arrived, don't resend"

// echoHeader is an echo's first line: who wrote it, from where, to whom, and
// how the send stands.
func echoHeader(s echoSend) string { return echoAddress(s) + echoStateLine(s) }

// echoAddress is the part of an echo's header that never changes: who wrote
// it, from where, to whom.
func echoAddress(s echoSend) string {
	head := "You"
	if where := surfaceWords(s.Surface); where != "" {
		head += " (from " + where + ")"
	}
	if s.Label != "" {
		head += " → " + s.Label
	}
	return head
}

// echoStateLine is the part of an echo's header that follows the send: its
// state words, then the caveat while its delivery is uncertain.
func echoStateLine(s echoSend) string {
	line := ""
	if words := sendStateWords(s.State); words != "" {
		line += " · " + words
	}
	if s.Warning != "" {
		line += " · " + echoCaveat
	}
	return line
}

// EchoSend reads one of the human's sends as GET /conversation shows it: the
// page around the item, at Direct.
func (p *DaemonPeer) EchoSend(ctx context.Context, peer, id string) (echoSend, bool) {
	var page struct {
		Items []map[string]any `json:"items"`
	}
	q := url.Values{"peer": {peer}, "zoom": {"direct"}, "around": {id}, "limit": {"5"}}
	resp, err := p.JSON(ctx, http.MethodGet, "/conversation?"+q.Encode(), nil, &page)
	if err != nil || resp.StatusCode >= 300 {
		return echoSend{}, false
	}
	for _, it := range page.Items {
		if textField(it, "id") != id {
			continue
		}
		to, _ := it["to"].(map[string]any)
		// Named as every sender line is: the label, else @name, else "an
		// agent" (on its machine), never a bare "@".
		label := senderLabel(firstText(textField(to, "label"), textField(it, "peer_label")),
			firstText(textField(to, "name"), textField(it, "peer_name")), firstNonNil(to["remote"], it["remote"]))
		return echoSend{
			ID: id, Peer: peer, Text: textField(it, "text"), State: textField(it, "state"), Surface: textField(it, "surface"), Label: label,
			Warning: textField(it, "delivery_warning"),
		}, true
	}
	return echoSend{}, false
}

// RenderedRef is the surface's own message id an item was rendered as there,
// "" when it never was.
func (p *DaemonPeer) RenderedRef(ctx context.Context, id, surface string) string {
	var item struct {
		Pushes []map[string]any `json:"pushes"`
	}
	resp, err := p.JSON(ctx, http.MethodGet, "/inbox/"+url.PathEscape(id), nil, &item)
	if err != nil || resp.StatusCode >= 300 {
		return ""
	}
	for _, push := range item.Pushes {
		if textField(push, "surface") == surface && textField(push, "surface_ref") != "" {
			return textField(push, "surface_ref")
		}
	}
	return ""
}

// RecordRendered records that surface showed item as ref, and as each of
// more (its other messages there), so a reply to any of them finds it.
func (p *DaemonPeer) RecordRendered(ctx context.Context, id, surface, ref string, more ...string) error {
	body := map[string]any{"surface": surface, "surface_ref": ref}
	if len(more) > 0 {
		body["surface_refs"] = more
	}
	resp, err := p.JSON(ctx, http.MethodPost, "/inbox/"+url.PathEscape(id)+"/rendered", body, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("record rendered %s: %s", id, resp.Status)
	}
	return nil
}

// Events follows GET /events/stream, calling handle with each event in
// order, and reconnects (resuming after the last event seen) until ctx ends.
// The stream is the daemon's push, so nothing here polls.
func (p *DaemonPeer) Events(ctx context.Context, handle func(map[string]any)) error {
	client := &http.Client{} // a stream: no overall timeout
	since, wait := "", time.Second
	for ctx.Err() == nil {
		last, err := p.readEvents(ctx, client, since, handle)
		if last != "" {
			since, wait = last, time.Second
		}
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			log.Printf("mobile: event stream: %v; reconnecting in %s", err, wait)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
	return ctx.Err()
}

func (p *DaemonPeer) readEvents(ctx context.Context, client *http.Client, since string, handle func(map[string]any)) (string, error) {
	path := "/events/stream"
	if since != "" {
		path += "?since=" + url.QueryEscape(since)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+path, nil)
	if err != nil {
		return "", err
	}
	if p.auth != "" {
		req.Header.Set("Authorization", "Bearer "+p.auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("events stream: %s", resp.Status)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	last := ""
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue // a keepalive comment or a blank separator
		}
		var event map[string]any
		if json.Unmarshal([]byte(line[len("data: "):]), &event) != nil {
			continue
		}
		if id := textField(event, "id"); id != "" {
			last = id
		}
		handle(event)
	}
	return last, scanner.Err()
}
