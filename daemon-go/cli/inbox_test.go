package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// #762 items 1 and 9: the CLI lists what needs you first, sends and
// forwards through the conversation front door, and labels closings.
func TestInboxVerbsCallTheDaemon(t *testing.T) {
	var got []string
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if r.URL.Path == "/conversation" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "correlation_id": "ask-9", "peer": "repow-1-b", "forwarded": "delegated"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"id": "inb-1", "kind": "ask", "from": "alpha", "text": "which branch?"}}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}

	for name, argv := range map[string][]string{
		"list":    {"list"},
		"needs":   {"list", "--needs"},
		"send":    {"send", "@beta", "rebase", "please"},
		"send*":   {"send", "what's", "up?"},
		"forward": {"forward", "inb-1", "@beta", "yours"},
	} {
		if code := inboxCommand(c, argv); code != 0 {
			t.Fatalf("%s exited %d", name, code)
		}
	}
	for _, want := range []string{"GET /inbox?needs_reply=1", "GET /inbox?unread=1", "POST /conversation"} {
		if !strings.Contains(strings.Join(got, "\n"), want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	var sends, forwards int
	for _, body := range bodies {
		if body == nil || body["surface"] != "cli" {
			continue
		}
		if key, _ := body["idempotency_key"].(string); !strings.HasPrefix(key, "cli:") {
			t.Fatalf("send without an idempotency key: %+v", body)
		}
		switch {
		case body["forward"] == "inb-1":
			forwards++
			if body["to"] != "beta" || body["text"] != "yours" {
				t.Fatalf("forward = %+v", body)
			}
		case body["to"] == "beta":
			sends++
			if body["text"] != "rebase please" {
				t.Fatalf("send = %+v", body)
			}
		case body["to"] == nil:
			sends++ // to the orchestrator
		}
	}
	if sends != 2 || forwards != 1 {
		t.Fatalf("sends %d forwards %d: %+v", sends, forwards, bodies)
	}
	if code := inboxCommand(c, []string{"forward", "inb-1", "beta"}); code == 0 {
		t.Fatal("a forward needs @PEER")
	}
}

// A forward accepted with a warning (an uncertain delivery to another
// machine) prints it (#1369 review).
func TestInboxForwardPrintsItsWarning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "correlation_id": "ask-9", "forwarded": "delegated", "warning": "delivery to bob@beta is uncertain; do not delegate again"})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	out := captureStdout(t, func() {
		if code := inboxCommand(c, []string{"forward", "inb-1", "@bob@beta"}); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
	if !strings.Contains(out, "warning: delivery to bob@beta is uncertain; do not delegate again") {
		t.Fatalf("printed %q", out)
	}
}

func TestInboxLineSaysHowAnItemClosed(t *testing.T) {
	sender := map[string]any{"from": "alpha", "from_peer_id": "repow-1-alpha"}
	with := func(fields map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range sender {
			out[k] = v
		}
		for k, v := range fields {
			out[k] = v
		}
		return out
	}
	for _, tc := range []struct {
		item map[string]any
		want string
	}{
		{with(map[string]any{"resolution": "withdrawn", "resolved_by": "repow-1-alpha", "resolution_reason": "done myself"}), "[Withdrawn by @alpha: done myself]"},
		{with(map[string]any{"resolution": "resolved"}), "[Resolved by @alpha]"},
		{with(map[string]any{"resolution": "withdrawn", "resolved_by": "operator"}), "[Withdrawn by the operator]"},
		{with(map[string]any{"resolution": "withdrawn", "resolved_by": "repow-1-orch"}), "[Withdrawn by an orchestrator]"},
		{with(map[string]any{"resolution": "expired", "resolved_by": "daemon"}), "[Expired]"},
		{with(map[string]any{"replied": true}), ""},
		{with(map[string]any{"delivery": "uncertain", "delivery_warning": "delivery to bob@beta is uncertain; do not delegate again"}), "[delivery to bob@beta is uncertain; do not delegate again]"},
		{with(map[string]any{"delivery": "uncertain"}), "[uncertain: do not resend]"},
	} {
		line := inboxLine(tc.item)
		if tc.want == "" && strings.Contains(line, "[") || tc.want != "" && !strings.HasSuffix(line, tc.want) {
			t.Fatalf("inboxLine(%v) = %q, want suffix %q", tc.item, line, tc.want)
		}
	}
}

// The peer CLI's forward and delegate print a handoff's uncertain-delivery
// warning, as inbox forward does (#1369 review).
func TestPeerForwardAndDelegatePrintTheirWarning(t *testing.T) {
	const warning = "delivery to bob@beta is uncertain; do not delegate again"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/delegate") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "delegated_to": "bob@beta", "warning": warning})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "delegated", "delegated": map[string]any{"ok": true, "warning": warning}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	for name, run := range map[string]func() int{
		"forward":  func() int { return runPeerForward(c, parse([]string{"msg-1", "bob@beta", "--from-peer", "alpha"})) },
		"delegate": func() int { return runPeerDelegate(c, parse([]string{"ask-1", "bob@beta", "--from-peer", "alpha"})) },
	} {
		out := captureStdout(t, func() {
			if code := run(); code != 0 {
				t.Fatalf("%s: exit %d", name, code)
			}
		})
		if !strings.Contains(out, "warning: "+warning) {
			t.Fatalf("%s printed %q", name, out)
		}
	}
}

// A quoted forward (a copy, not a moved ask) whose delivery reads uncertain
// warns too: running it again would send a second copy (#1369 review).
func TestPeerForwardOfAQuotedCopyPrintsItsUncertainty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "sent", "sent": map[string]any{"to": "bob@beta", "state": "uncertain", "note": "delivery to bob@beta is uncertain (its connection ended before it confirmed)"}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	out := captureStdout(t, func() {
		if code := runPeerForward(c, parse([]string{"msg-1", "bob@beta", "--from-peer", "alpha"})); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
	if !strings.Contains(out, "warning: delivery to bob@beta is uncertain (its connection ended before it confirmed); do not forward it again") {
		t.Fatalf("printed %q", out)
	}
}

// send says an uncertain delivery's note: on its line with --expect-reply,
// and before the wait with --wait, so a wait that times out still leaves the
// sender knowing not to resend (#1369 review).
func TestSendSaysAnUncertainDeliveryBeforeItWaits(t *testing.T) {
	const note = "delivery to bob@beta is uncertain (its connection ended before it confirmed); do not resend; wait on the thread"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "still pending"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"thread_id": "ask-1", "recipients": []any{map[string]any{"to": "bob@beta", "delivery_id": "ask-1", "state": "uncertain", "note": note}}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	out := captureStdout(t, func() {
		runPeerSend(c, parse([]string{"bob@beta", "hi", "--expect-reply", "--from-peer", "alpha"}, "expect-reply", "wait", "json"))
	})
	if !strings.Contains(out, "(uncertain): "+note) {
		t.Fatalf("--expect-reply printed %q", out)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	_ = captureStdout(t, func() {
		runPeerSend(c, parse([]string{"bob@beta", "hi", "--wait", "--from-peer", "alpha"}, "expect-reply", "wait", "json"))
	})
	_ = w.Close()
	os.Stderr = old
	errOut, _ := io.ReadAll(r)
	if !strings.Contains(string(errOut), "warning: "+note+" (thread ask-1)") {
		t.Fatalf("--wait warned %q", errOut)
	}
}

// reply says an uncertain delivery of its new mail, which a repeat would
// send twice (#1369 review).
func TestReplyPrintsAnUncertainSend(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "sent", "thread_id": "msg-1", "sent": map[string]any{"to": "bob@beta", "state": "uncertain"}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	out := captureStdout(t, func() {
		runPeerReply(c, parse([]string{"msg-1", "thanks", "--from-peer", "alpha"}))
	})
	if !strings.Contains(out, "warning: delivery to bob@beta is uncertain; do not send it again") {
		t.Fatalf("printed %q", out)
	}
}

// The human's reply that may not have arrived says so, and so does the item
// when checked before resending (#1441).
func TestHumanInboxShowsAnUncertainDelivery(t *testing.T) {
	const note = "delivery to bob@beta is uncertain; do not resend"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/reply") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "action": "replied", "replied": true, "sent_item": "inb-6", "warning": note})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "inb-5", "kind": "notify", "from": "you", "text": "ship it", "delivery": "uncertain", "delivery_warning": note})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	for _, argv := range [][]string{{"reply", "inb-4", "ship", "it"}, {"show", "inb-5"}} {
		out := captureStdout(t, func() {
			if code := inboxCommand(c, argv); code != 0 {
				t.Fatalf("%v exited %d", argv, code)
			}
		})
		if !strings.Contains(out, "warning: "+note) || argv[0] == "reply" && !strings.Contains(out, note+" (inb-6)") {
			t.Fatalf("%v printed %q", argv, out)
		}
	}
}

// A wait that ends on an undelivered warning prints the warning (#1470).
func TestWaitPrintsAnUndeliveredWarning(t *testing.T) {
	const warning = "Not delivered: the agent's copy never reached it (given up after 5 tries). The ask stays open: the agent may still have it another way, and a late reply arrives as mail."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending", "undelivered": "lost", "message": warning})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	if out := captureStdout(t, func() { waitAndPrint(c, "alpha", "ask-1", 5) }); !strings.Contains(out, warning) {
		t.Fatalf("wait printed %q", out)
	}
}
