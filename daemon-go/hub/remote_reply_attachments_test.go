package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/state"
)

// #1205: bob on beta answers alpha's ask with a file. The file reaches the
// asker on alpha, read from alpha's own store with beta's bytes, and both
// ends record the reply's files.
func TestAReplyWithAttachmentsToARemoteAskCarriesThemToTheAsker(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	alphaStore := withStore(t, alpha)
	withStore(t, beta)
	log := beta.upload(t, "build.log", "ok 42")

	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42, log attached", "attachments": []map[string]any{log}}); code != http.StatusOK {
		t.Fatalf("bob's reply = %d %+v", code, out)
	}
	frame := asker.next(t, "] 42, log attached")
	paths := attachmentPaths(frame)
	if len(paths) != 1 {
		t.Fatalf("the asker's frame lists %v", frame["attachments"])
	}
	mustReadInStore(t, alphaStore, paths[0], "ok 42")
	ctx := context.Background()
	in, _ := beta.store.GetInbound(ctx, cid)
	out, _ := alpha.store.GetOutbound(ctx, cid)
	if len(in.ReplyAttachments) != 1 || len(out.ReplyAttachments) != 1 || in.ReplyAttachments[0] != out.ReplyAttachments[0] {
		t.Fatalf("beta recorded %v, alpha %v", in.ReplyAttachments, out.ReplyAttachments)
	}
	if beta.h.remote.takeReplyRefs(cid) != nil {
		t.Fatal("the settled reply left its references behind")
	}
}

// The push is lost: the asker's wait reads the result back from beta, files
// included, since beta kept them on its record.
func TestALostSettlementPushLosesNoFiles(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	alphaStore := withStore(t, alpha)
	withStore(t, beta)
	beta.h.remote.link.(*meshLink).lose = func(path string) bool { return path == "/remote/settled" }
	log := beta.upload(t, "build.log", "ok 42")

	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42", "attachments": []map[string]any{log}}); code != http.StatusOK {
		t.Fatalf("bob's reply = %d %+v", code, out)
	}
	asker.quiet(t, 200*time.Millisecond)
	_, wait := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 5})
	paths := attachmentPaths(wait)
	if wait["status"] != "resolved" || wait["reply"] != "42" || len(paths) != 1 {
		t.Fatalf("wait = %v", wait)
	}
	mustReadInStore(t, alphaStore, paths[0], "ok 42")
}

// The uploads are all or nothing: when one file does not reach the asker's
// machine, the reply is refused naming the file, nothing settles, the asker
// hears nothing, and the ask stays open for a reply without it.
func TestAReplyWhoseFileDoesNotReachTheAskerLeavesTheAskOpen(t *testing.T) {
	for _, status := range []int{http.StatusRequestEntityTooLarge, http.StatusGatewayTimeout, http.StatusNotFound} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			_, alpha, beta, asker, bob, cid := heldAsk(t)
			withStore(t, alpha)
			withStore(t, beta)
			first, second := beta.upload(t, "first.txt", "1"), beta.upload(t, "second.txt", "2")
			var uploads atomic.Int32
			beta.h.remote.link.(*meshLink).refuse = func(p string) int {
				if p == "/remote/attachments" && uploads.Add(1) == 2 {
					return status
				}
				return 0
			}
			code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42", "attachments": []map[string]any{first, second}})
			detail := fmt.Sprint(out)
			if code != status || !strings.Contains(detail, "attachment second.txt") || !strings.Contains(detail, "did not reach alpha") || !strings.Contains(detail, "Nothing was sent and the ask stays open") {
				t.Fatalf("bob's reply = %d %v", code, out)
			}
			if ask, _ := beta.asks.Get(cid); ask.Closed {
				t.Fatalf("the ask on beta = %+v", ask)
			}
			if beta.h.remote.takeReplyRefs(cid) != nil {
				t.Fatal("a refused reply left its references behind")
			}
			asker.quiet(t, 200*time.Millisecond)

			beta.h.remote.link.(*meshLink).refuse = nil
			if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42"}); code != http.StatusOK {
				t.Fatalf("bob's reply without the files = %d %+v", code, out)
			}
			if paths := attachmentPaths(asker.next(t, "] 42")); len(paths) != 0 {
				t.Fatalf("the retry carried %v", paths)
			}
		})
	}
}

// An asker machine that takes attachments but not a reply's (#1207 without
// #1205) would keep the text and drop the files, so the reply is refused
// before anything is uploaded, and the ask stays open.
func TestAReplyToAnOlderAskerMachineIsRefusedAndTheAskStaysOpen(t *testing.T) {
	mesh, alpha, beta, asker, bob, cid := heldAsk(t)
	alphaStore := withStore(t, alpha)
	withStore(t, beta)
	mesh.mu.Lock()
	mesh.noReplyFiles["alpha"] = true
	mesh.mu.Unlock()
	log := beta.upload(t, "build.log", "ok 42")

	code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42", "attachments": []map[string]any{log}})
	detail := fmt.Sprint(out)
	if code != http.StatusUnprocessableEntity || !strings.Contains(detail, "alpha runs a version that cannot receive a reply's attachments") || !strings.Contains(detail, "the ask stays open") {
		t.Fatalf("bob's reply = %d %v", code, out)
	}
	if ask, _ := beta.asks.Get(cid); ask.Closed {
		t.Fatalf("the ask on beta = %+v", ask)
	}
	asker.quiet(t, 200*time.Millisecond)
	if n := storedFiles(t, alphaStore); n != 0 {
		t.Fatalf("alpha stored %d files", n)
	}
}

// A reply's upload is authorized by the ask: an open ask alpha sent to the
// calling machine, for its asker. Anything else is 404, whoever can reach
// whom.
func TestAReplyUploadIsAuthorizedByTheAsk(t *testing.T) {
	mesh, alpha, beta, asker, bob, cid := heldAsk(t)
	withStore(t, alpha)
	withStore(t, beta)
	other := alpha.agent(t, "other", "proj", nil)
	gamma := newRemoteDaemon(t, mesh, "gamma", filepath.Join(t.TempDir(), "gamma.db"))
	withStore(t, gamma)
	bobAs := state.RemotePrincipal{PeerID: string(bob.id), DisplayName: bob.name, Circle: "proj"}
	upload := func(from *remoteDaemon, toPeer, inReplyTo string) int {
		t.Helper()
		head, _ := json.Marshal(remoteAttachmentHeader{From: bobAs, ToPeer: toPeer, Filename: "f.txt", ContentType: "text/plain", InReplyTo: inReplyTo})
		var receipt remoteAttachmentReceipt
		status, _ := from.h.remote.machineRaw(context.Background(), "alpha", "/remote/attachments", append(append(head, '\n'), "x"...), &receipt)
		return status
	}
	for name, status := range map[string]int{
		"an ask alpha never sent":  upload(beta, string(asker.id), "ask-"+uuid.NewString()),
		"a peer that did not ask":  upload(beta, string(other.id), cid),
		"a machine not holding it": upload(gamma, string(asker.id), cid),
	} {
		if status != http.StatusNotFound {
			t.Errorf("%s: %d", name, status)
		}
	}
	if status := upload(beta, string(asker.id), cid); status != http.StatusOK {
		t.Fatalf("the holder's machine: %d", status)
	}
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42"}); code != http.StatusOK {
		t.Fatalf("ack = %d %v", code, out)
	}
	asker.next(t, "] 42")
	if status := upload(beta, string(asker.id), cid); status != http.StatusNotFound {
		t.Fatalf("a settled ask: %d", status)
	}
}

// The asker moved to another circle while bob worked: reach would no
// longer let bob write to it, but the reply rides on the ask, so its file
// arrives with it.
func TestAReplyReachesAnAskerThatLeftTheCircle(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	alphaStore := withStore(t, alpha)
	withStore(t, beta)
	alpha.h.reg.SetCircle(context.Background(), asker.id, "elsewhere")
	log := beta.upload(t, "status.txt", "green")
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "green", "attachments": []map[string]any{log}}); code != http.StatusOK {
		t.Fatalf("bob's reply = %d %+v", code, out)
	}
	paths := attachmentPaths(asker.next(t, "] green"))
	if len(paths) != 1 {
		t.Fatalf("the asker got %v", paths)
	}
	mustReadInStore(t, alphaStore, paths[0], "green")
}

// An id alpha does not hold (expired between the upload and the settle, or
// never uploaded) never refuses the settlement: the answer arrives, and says
// a file could not be found.
func TestAnUnknownFileNeverRefusesTheAnswer(t *testing.T) {
	_, alpha, beta, asker, _, cid := heldAsk(t)
	withStore(t, alpha)
	reply := "here"
	beta.h.pushSettled("alpha", remoteSettledRequest{ID: cid, CloseReason: "ack_with_msg", Reply: &reply, ReplyAttachments: []remoteAttachmentRef{{ID: uuid.NewString()}}, StoreEpoch: beta.h.remote.epoch})
	frame := asker.next(t, "] here")
	if text := fmt.Sprint(frame["text"]); !strings.Contains(text, "1 attachment of this reply could not be found on this machine") || len(attachmentPaths(frame)) != 0 {
		t.Fatalf("the asker got %v", frame)
	}
	if ask, _ := alpha.asks.Get(cid); !ask.Closed {
		t.Fatalf("the ask on alpha = %+v", ask)
	}
}

// A delegated ask: carol asks dave, dave hands it to bob on beta, and bob's
// file reaches carol with the answer, through the delegated close.
func TestADelegatedAskAnsweredWithAFileReachesTheAsker(t *testing.T) {
	for _, message := range []string{"8377", ""} {
		t.Run(fmt.Sprintf("message=%q", message), func(t *testing.T) {
			_, alpha, beta := twoMachines(t)
			alphaStore := withStore(t, alpha)
			withStore(t, beta)
			carol := alpha.agent(t, "carol", "team", nil)
			dave := alpha.agent(t, "dave", "team", nil)
			bob := beta.agent(t, "bob", "team", nil)
			_, asked := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "which port?"})
			cid := asked["correlation_id"].(string)
			dave.next(t, "which port?")
			if code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(dave.id), "message_id": cid, "to": bob.name + "@beta"}); code != http.StatusOK || out["outcome"] != "delegated" {
				t.Fatalf("dave's forward = %d %+v", code, out)
			}
			carrier, _ := bob.next(t, "which port?")["correlation_id"].(string)
			log := beta.upload(t, "ports.txt", "8377")
			if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": carrier, "from_peer": string(bob.id), "message": message, "attachments": []map[string]any{log}}); code != http.StatusOK {
				t.Fatalf("bob's reply = %d %+v", code, out)
			}
			paths := attachmentPaths(carol.next(t, "#"+cid))
			if len(paths) != 1 {
				t.Fatalf("carol got %v", paths)
			}
			mustReadInStore(t, alphaStore, paths[0], "8377")
		})
	}
}

// A reply that is only a file, no text, still carries it.
func TestAFileOnlyReplyCarriesTheFile(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	alphaStore := withStore(t, alpha)
	withStore(t, beta)
	log := beta.upload(t, "build.log", "ok 42")
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "attachments": []map[string]any{log}}); code != http.StatusOK {
		t.Fatalf("bob's reply = %d %+v", code, out)
	}
	paths := attachmentPaths(asker.next(t, "#"+cid))
	if len(paths) != 1 {
		t.Fatalf("the asker got %v", paths)
	}
	mustReadInStore(t, alphaStore, paths[0], "ok 42")
}

// #1217: an ask from alpha held on beta and delegated on to gamma. Gamma's
// file goes to beta under beta's carrier ask, and beta's delegated close
// re-ships it to alpha before settling alpha's ask: two hops, each
// authorized by its own ask.
func TestAFileFromAThirdMachineReachesTheAskerThroughTheDelegation(t *testing.T) {
	mesh := newMesh()
	dir := t.TempDir()
	alpha := newRemoteDaemon(t, mesh, "alpha", filepath.Join(dir, "alpha.db"))
	beta := newRemoteDaemon(t, mesh, "beta", filepath.Join(dir, "beta.db"))
	gamma := newRemoteDaemon(t, mesh, "gamma", filepath.Join(dir, "gamma.db"))
	alphaStore := withStore(t, alpha)
	withStore(t, beta)
	withStore(t, gamma)
	carol := alpha.agent(t, "carol", "team", nil)
	bob := beta.agent(t, "bob", "team", nil)
	gina := gamma.agent(t, "gina", "team", nil)
	_, asked := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": bob.name + "@beta", "text": "which port?"})
	cid := asked["correlation_id"].(string)
	bob.next(t, "which port?")
	if code, out := beta.post(t, "/forward", map[string]any{"from_peer": string(bob.id), "message_id": cid, "to": gina.name + "@gamma"}); code != http.StatusOK || out["outcome"] != "delegated" {
		t.Fatalf("bob's forward = %d %+v", code, out)
	}
	carrier, _ := gina.next(t, "which port?")["correlation_id"].(string)
	file := gamma.upload(t, "ports.txt", "8377")
	if code, out := gamma.post(t, "/ack", map[string]any{"correlation_id": carrier, "from_peer": string(gina.id), "message": "8377", "attachments": []map[string]any{file}}); code != http.StatusOK {
		t.Fatalf("gina's reply = %d %+v", code, out)
	}
	paths := attachmentPaths(carol.next(t, "#"+cid))
	if len(paths) != 1 {
		t.Fatalf("carol got %v", paths)
	}
	mustReadInStore(t, alphaStore, paths[0], "8377")
}
