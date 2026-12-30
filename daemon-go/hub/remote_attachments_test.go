package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/state"
)

// withStore gives a test daemon its own attachment store (two daemons in
// one test share a HOME).
func withStore(t *testing.T, d *remoteDaemon) *attachmentBindings {
	t.Helper()
	root := t.TempDir()
	public := filepath.Join(root, "attachments")
	if err := os.Mkdir(public, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := newAttachmentBindings(public, filepath.Join(root, "bindings"), true)
	if err != nil {
		t.Fatal(err)
	}
	d.h.attachmentBindingsMu.Lock()
	d.h.attachmentBindings = s
	d.h.attachmentBindingsMu.Unlock()
	return s
}

// upload puts a file in d's store as POST /attachments does, returning
// the descriptor an agent would send.
func (d *remoteDaemon) upload(t *testing.T, name, contents string) map[string]any {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreateFormFile("file", name)
	_, _ = part.Write([]byte(contents))
	_ = form.Close()
	res, err := http.Post(d.srv.URL+"/attachments", form.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("upload %s = %d %v", name, res.StatusCode, out)
	}
	return out
}

func storedFiles(t *testing.T, s *attachmentBindings) int {
	t.Helper()
	entries, err := os.ReadDir(s.instancesDir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// attachmentPaths are the paths a delivered frame lists.
func attachmentPaths(frame map[string]any) []string {
	var out []string
	items, _ := frame["attachments"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if p, _ := item["path"].(string); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// mustReadInStore is a delivered path: in the target's store, with the
// sender's bytes.
func mustReadInStore(t *testing.T, store *attachmentBindings, path, want string) {
	t.Helper()
	if filepath.Dir(path) != store.bytesDir {
		t.Fatalf("attachment at %s, outside the target's store %s", path, store.bytesDir)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("attachment %s = %q %v, want %q", path, got, err, want)
	}
}

// An ask to a peer on another machine carries its attachments: the files
// are uploaded to the target's own store first, and the recipient's frame
// names the target's copies (#1134).
func TestAskCarriesAttachmentsAcrossMachines(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	withStore(t, alpha)
	betaStore := withStore(t, beta)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	report, chart := alpha.upload(t, "report.txt", "all green"), alpha.upload(t, "chart.csv", "a,b\n1,2\n")

	status, out := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "see files", "attachments": []map[string]any{report, chart}})
	if status != http.StatusOK || out["correlation_id"] == nil {
		t.Fatalf("ask = %d %v", status, out)
	}
	frame := bob.next(t, "see files")
	paths := attachmentPaths(frame)
	if len(paths) != 2 {
		t.Fatalf("bob's frame lists %v", frame["attachments"])
	}
	mustReadInStore(t, betaStore, paths[0], "all green")
	mustReadInStore(t, betaStore, paths[1], "a,b\n1,2\n")
}

// A notify carries them the same way.
func TestNotifyCarriesAttachmentsAcrossMachines(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	withStore(t, alpha)
	betaStore := withStore(t, beta)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	shot := alpha.upload(t, "shot.png", "PNG")

	if status, out := alpha.post(t, "/notify", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "screenshot", "attachments": []map[string]any{shot}}); status != http.StatusOK || out["delivered"] != true {
		t.Fatalf("notify = %d %v", status, out)
	}
	paths := attachmentPaths(bob.next(t, "screenshot"))
	if len(paths) != 1 {
		t.Fatalf("bob got paths %v", paths)
	}
	mustReadInStore(t, betaStore, paths[0], "PNG")
}

// A machine on a version without remote_attachments is refused before
// anything is uploaded or sent: an older daemon would ignore the field and
// deliver the text alone.
func TestAnOldMachineIsRefusedAttachmentsAndHearsNothing(t *testing.T) {
	mesh, alpha, beta := twoMachines(t)
	withStore(t, alpha)
	betaStore := withStore(t, beta)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	mesh.mu.Lock()
	mesh.old["beta"] = true
	mesh.mu.Unlock()
	file := alpha.upload(t, "a.txt", "x")

	for _, path := range []string{"/ask", "/notify"} {
		status, out := alpha.post(t, path, map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "with file", "attachments": []map[string]any{file}})
		if status != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(out), "beta runs a version that cannot receive attachments") || !strings.Contains(fmt.Sprint(out), "nothing was sent") {
			t.Fatalf("%s to an old machine = %d %v", path, status, out)
		}
	}
	bob.quiet(t, 200*time.Millisecond)
	if n := storedFiles(t, betaStore); n != 0 {
		t.Fatalf("beta stored %d files", n)
	}
	if rows, _ := alpha.store.UnsettledOutbound(context.Background()); len(rows) != 0 {
		t.Fatalf("alpha recorded %+v", rows)
	}
}

// A relay that refuses an attachment for its body budget (429, native
// #1507) is answered at once: the caller gets 429 carrying the relay's
// detail (the fake link's "refused"), the daemon does not retry, and
// nothing is delivered.
func TestARelayBusyRefusalOfAnAttachmentReachesTheCaller(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	withStore(t, alpha)
	betaStore := withStore(t, beta)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	var tries atomic.Int32
	alpha.h.remote.link.(*meshLink).refuse = func(path string) int {
		if path == "/remote/attachments" {
			tries.Add(1)
			return http.StatusTooManyRequests
		}
		return 0
	}
	file := alpha.upload(t, "big.bin", "large")

	status, out := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "with file", "attachments": []map[string]any{file}})
	if status != http.StatusTooManyRequests || !strings.Contains(fmt.Sprint(out), "HTTP 429") || !strings.Contains(fmt.Sprint(out), "refused") || !strings.Contains(strings.ToLower(fmt.Sprint(out)), "nothing was sent") {
		t.Fatalf("ask past the relay's budget = %d %v", status, out)
	}
	if n := tries.Load(); n != 1 {
		t.Fatalf("the attachment was tried %d times, want 1 (no retry)", n)
	}
	bob.quiet(t, 200*time.Millisecond)
	if n := storedFiles(t, betaStore); n != 0 {
		t.Fatalf("beta stored %d files", n)
	}
}

// An attachment that is not in the sender's own store is refused before
// anything is recorded or sent: a source ships only files it holds, never
// an arbitrary path.
func TestAnAttachmentNotInTheSendersStoreSendsNothing(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	withStore(t, alpha)
	withStore(t, beta)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	kept := alpha.upload(t, "kept.txt", "x")

	for _, attachments := range [][]map[string]any{
		{{"name": "a.txt"}},
		{{"path": "/etc/hosts", "filename": "hosts"}},
		{kept, {"id": uuid.NewString(), "filename": "gone.txt"}},
	} {
		status, out := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "see file", "attachments": attachments})
		last := attachmentLabel(attachments[len(attachments)-1])
		if status != http.StatusUnprocessableEntity || out["correlation_id"] != nil || !strings.Contains(fmt.Sprint(out), "attachment "+last+" is not in this machine's attachment store") {
			t.Fatalf("ask with %v = %d %v", attachments, status, out)
		}
	}
	bob.quiet(t, 200*time.Millisecond)
	if rows, _ := alpha.store.UnsettledOutbound(context.Background()); len(rows) != 0 {
		t.Fatalf("alpha recorded %+v", rows)
	}
}

// The upload is all or nothing from the sender's view: when one file does
// not reach the target (too large for the tunnel, a timeout, a refusal of
// the sender), no ask or notify goes out, and the sender gets one error
// naming the file and the reason.
func TestAFailedUploadSendsNothing(t *testing.T) {
	for _, status := range []int{http.StatusRequestEntityTooLarge, http.StatusGatewayTimeout, http.StatusNotFound} {
		for _, path := range []string{"/ask", "/notify"} {
			t.Run(fmt.Sprintf("%d%s", status, path), func(t *testing.T) {
				_, alpha, beta := twoMachines(t)
				withStore(t, alpha)
				withStore(t, beta)
				asker := alpha.agent(t, "asker", "proj", nil)
				bob := beta.agent(t, "bob", "proj", nil)
				first, second := alpha.upload(t, "first.txt", "1"), alpha.upload(t, "second.txt", "2")
				var uploads atomic.Int32
				alpha.h.remote.link.(*meshLink).refuse = func(p string) int {
					if p == "/remote/attachments" && uploads.Add(1) == 2 {
						return status
					}
					return 0
				}

				code, out := alpha.post(t, path, map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "two files", "attachments": []map[string]any{first, second}})
				detail := fmt.Sprint(out)
				if code != status || !strings.Contains(detail, "attachment second.txt") || !strings.Contains(detail, "did not reach beta") || !strings.Contains(detail, fmt.Sprintf("HTTP %d", status)) || !strings.Contains(detail, "Nothing was sent") {
					t.Fatalf("%s = %d %v", path, code, out)
				}
				bob.quiet(t, 200*time.Millisecond)
				if rows, _ := alpha.store.UnsettledOutbound(context.Background()); len(rows) != 0 {
					t.Fatalf("alpha recorded %+v", rows)
				}
			})
		}
	}
}

// The target names only files in its own store: a create that references
// anything else is refused whole, so a sender never names a path there.
func TestTheTargetNamesOnlyItsOwnFiles(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	withStore(t, alpha)
	withStore(t, beta)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	ctx := context.Background()
	from := state.RemotePrincipal{PeerID: string(asker.id), DisplayName: asker.name, Circle: "proj"}
	target, epoch, err := alpha.h.resolveRemote(ctx, from, bob.name, "beta")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{uuid.NewString(), "../../etc/hosts", ""} {
		status, err := alpha.h.remote.machineCall(ctx, "beta", "/remote/notify", remoteCreateRequest{ID: newRemoteID("notif"), From: from, ToPeer: target.PeerID, Text: "forged", ExpectedEpoch: epoch, Attachments: []remoteAttachmentRef{{ID: ref}}}, nil)
		if status != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(err), "is not on this machine") {
			t.Fatalf("reference %q = %d %v", ref, status, err)
		}
	}
	bob.quiet(t, 200*time.Millisecond)
}

// An upload is held to the reach rules of the send it is for, and to a
// local upload's size.
func TestRemoteUploadIsBoundedByReachAndSize(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	withStore(t, alpha)
	betaStore := withStore(t, beta)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	dave := beta.agent(t, "dave", "other", nil)
	ctx := context.Background()
	from := state.RemotePrincipal{PeerID: string(asker.id), DisplayName: asker.name, Circle: "proj"}
	upload := func(to string, data []byte) (int, error) {
		head, _ := json.Marshal(remoteAttachmentHeader{From: from, ToPeer: to, Filename: "f.bin"})
		return alpha.h.remote.machineRaw(ctx, "beta", "/remote/attachments", append(append(head, '\n'), data...), nil)
	}
	if status, err := upload(string(dave.id), []byte("x")); status != http.StatusNotFound {
		t.Fatalf("upload for a peer the sender cannot reach = %d %v", status, err)
	}
	if status, err := upload(string(bob.id), bytes.Repeat([]byte("x"), maxAttachmentFileSize+1)); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize upload = %d %v", status, err)
	}
	if n := storedFiles(t, betaStore); n != 0 {
		t.Fatalf("beta stored %d files", n)
	}
	if status, err := upload(string(bob.id), bytes.Repeat([]byte("x"), maxAttachmentFileSize)); status != http.StatusOK {
		t.Fatalf("a 10 MiB upload = %d %v", status, err)
	}
}

// A note to the human from a machine that is not home goes home with its
// attachments: they are uploaded to home's store, and the human's inbox item
// there names home's copies (#1134).
func TestNoteToTheHumanCarriesAttachmentsHome(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	homeStore := withStore(t, alpha)
	withStore(t, beta)
	bob := beta.agent(t, "bob", "1", nil)
	shot := beta.upload(t, "shot.png", "PNG")
	code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "screenshot", "attachments": []map[string]any{shot}})
	if code != http.StatusOK || out["warning"] != nil {
		t.Fatalf("note with attachments = %d %+v", code, out)
	}
	item := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "screenshot" })
	if len(item.Attachments) != 1 {
		t.Fatalf("home item attachments %+v", item.Attachments)
	}
	path, _ := item.Attachments[0]["path"].(string)
	mustReadInStore(t, homeStore, path, "PNG")
	if items, _ := beta.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 0 {
		t.Fatalf("beta kept %+v", items)
	}
}

// A note whose attachments cannot go home (home runs an older version, or a
// file is not one this machine can ship) stays in this machine's inbox, as
// every such note did before, and the sender is told the human may not see
// it: in /notify's warning and in notify_peer's result.
func TestANoteThatCannotGoHomeStaysHereWithAWarning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		old    bool
		attach func(beta *remoteDaemon) map[string]any
		why    string
	}{
		{"older home", true, func(beta *remoteDaemon) map[string]any { return beta.upload(t, "shot.png", "PNG") }, "home alpha runs an older version that cannot receive attachments"},
		{"file not in the store", false, func(*remoteDaemon) map[string]any { return map[string]any{"name": "a.png", "path": "/tmp/a.png"} }, "attachment a.png is not in this machine's attachment store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mesh, alpha, beta := humanMesh(t)
			withStore(t, alpha)
			withStore(t, beta)
			mesh.mu.Lock()
			mesh.old["alpha"] = tc.old
			mesh.mu.Unlock()
			bob := beta.agent(t, "bob", "1", nil)
			file := tc.attach(beta)
			want := "note and attachments kept on beta, not sent home: " + tc.why + ", so the human may not see them"

			code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "over http", "attachments": []map[string]any{file}})
			if code != http.StatusOK || out["warning"] != want {
				t.Fatalf("/notify = %d warning %q, want %q", code, out["warning"], want)
			}
			sent, err := beta.h.sendMail(context.Background(), beta.h.ask.delivery, SendRequest{FromPeer: string(bob.id), To: "human", Message: "over mcp", Attachments: []map[string]any{file}})
			if err != nil {
				t.Fatal(err)
			}
			if text := sendToolResult(sent); !strings.Contains(text, ": "+want) {
				t.Fatalf("send = %q", text)
			}
			for _, text := range []string{"over http", "over mcp"} {
				waitInbox(t, beta, func(it state.InboxItem) bool { return it.Text == text && len(it.Attachments) == 1 })
			}
			if items, _ := alpha.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 0 {
				t.Fatalf("home got %+v", items)
			}
		})
	}
}

// A note bound for a home that takes attachments is all or nothing like any
// send: a file that does not arrive fails it, in neither inbox.
func TestANoteWhoseFileDoesNotReachHomeFails(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	withStore(t, alpha)
	withStore(t, beta)
	bob := beta.agent(t, "bob", "1", nil)
	shot := beta.upload(t, "shot.png", "PNG")
	beta.h.remote.link.(*meshLink).refuse = func(p string) int {
		if p == "/remote/attachments" {
			return http.StatusGatewayTimeout
		}
		return 0
	}
	code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "screenshot", "attachments": []map[string]any{shot}})
	if code != http.StatusGatewayTimeout || !strings.Contains(fmt.Sprint(out), "attachment shot.png") || !strings.Contains(fmt.Sprint(out), "Nothing was sent") {
		t.Fatalf("note = %d %+v", code, out)
	}
	time.Sleep(200 * time.Millisecond)
	for _, d := range []*remoteDaemon{alpha, beta} {
		if items, _ := d.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 0 {
			t.Fatalf("%s inbox %+v", d.id, items)
		}
	}
}

// The human's send to an agent on another machine carries its attachments
// (#1134 step 4): a screenshot from the phone reaches the agent as a file
// on the agent's machine.
func TestHumanSendsAttachmentsToAnAgentOnAnotherMachine(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	withStore(t, alpha)
	betaStore := withStore(t, beta)
	bob := beta.agent(t, "bob", "1", nil)
	shot := alpha.upload(t, "shot.png", "PNG")

	code, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "look at this", "attachments": []map[string]any{shot}, "idempotency_key": "k", "surface": "ios"})
	if code != http.StatusOK || sent["id"] == nil {
		t.Fatalf("send = %d %+v", code, sent)
	}
	frame := bob.next(t, "look at this")
	if frame["from_role"] != "human" {
		t.Fatalf("bob heard %+v", frame)
	}
	paths := attachmentPaths(frame)
	if len(paths) != 1 {
		t.Fatalf("bob got paths %v", paths)
	}
	mustReadInStore(t, betaStore, paths[0], "PNG")
}

// The human's send is all or nothing too: an older machine, or a file that
// does not arrive, refuses it whole, naming why, and nothing is sent or
// recorded in the human's conversation.
func TestHumansSendWithAttachmentsThatCannotCrossSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		old    bool
		status int
		want   string
	}{
		{"older machine", true, http.StatusUnprocessableEntity, "beta runs a version that cannot receive attachments"},
		{"upload times out", false, http.StatusGatewayTimeout, "attachment shot.png (3 bytes) did not reach beta"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mesh, alpha, beta := humanMesh(t)
			withStore(t, alpha)
			withStore(t, beta)
			mesh.mu.Lock()
			mesh.old["beta"] = tc.old
			mesh.mu.Unlock()
			if !tc.old {
				alpha.h.remote.link.(*meshLink).refuse = func(p string) int {
					if p == "/remote/attachments" {
						return http.StatusGatewayTimeout
					}
					return 0
				}
			}
			bob := beta.agent(t, "bob", "1", nil)
			shot := alpha.upload(t, "shot.png", "PNG")
			code, out := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "look", "attachments": []map[string]any{shot}, "idempotency_key": "k", "surface": "ios"})
			if code != tc.status || !strings.Contains(fmt.Sprint(out), tc.want) || !strings.Contains(strings.ToLower(fmt.Sprint(out)), "nothing was sent") {
				t.Fatalf("send = %d %+v", code, out)
			}
			bob.quiet(t, 200*time.Millisecond)
			if items := humansSends(t, alpha); len(items) != 0 {
				t.Fatalf("the human's conversation recorded %+v", items)
			}
		})
	}
}
