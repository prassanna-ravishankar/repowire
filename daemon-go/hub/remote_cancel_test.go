package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/state"
)

// Pulling back an ask held on another machine (#1145).

// heldAsk is asker's ask, on alpha, held by bob on beta.
func heldAsk(t *testing.T) (*meshLink, *remoteDaemon, *remoteDaemon, *testAgent, *testAgent, string) {
	t.Helper()
	mesh, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	status, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "what is 6*7?"})
	if status != 200 || sent["error"] != nil {
		t.Fatalf("ask %d %v", status, sent)
	}
	bob.next(t, "what is 6*7?")
	return mesh, alpha, beta, asker, bob, sent["correlation_id"].(string)
}

func closedAs(d *remoteDaemon, cid, reason string) bool {
	ask, ok := d.asks.Get(cid)
	return ok && ask.Closed && ask.CloseReason == reason
}

// The asker withdraws its ask: the machine holding it closes it and tells
// its holder, and the ask closes here without a word back to the asker, who
// did it. The holder's answer after that is refused.
func TestTheAskerWithdrawsAnAskHeldOnAnotherMachine(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(asker.id), "message": "never mind"})
	if code != 200 {
		t.Fatalf("withdraw = %d %+v", code, out)
	}
	if told := bob.next(t, "withdrawn by its asker"); !strings.Contains(fmt.Sprint(told["text"]), "never mind") {
		t.Fatalf("bob was told %+v", told)
	}
	if !closedAs(beta, cid, pullWithdrawn) || !closedAs(alpha, cid, pullCancelled) {
		t.Fatal("the ask must be closed on both machines")
	}
	row, _ := alpha.store.GetOutbound(context.Background(), cid)
	if row.State != state.RemoteSettled || row.CloseReason != pullWithdrawn || !row.Delivered {
		t.Fatalf("the row = %+v, want settled withdrawn and delivered", row)
	}
	asker.quiet(t, 200*time.Millisecond)
	if code, _ := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "42", "from_peer": string(bob.id)}); code == 200 {
		t.Fatal("bob's answer to a withdrawn ask was taken")
	}
	asker.quiet(t, 200*time.Millisecond)
}

// An ask delegated to another machine (S2) is withdrawn the same way: the
// cross-machine ask that carries it is closed there.
func TestTheAskerWithdrawsAnAskDelegatedToAnotherMachine(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	carol := alpha.agent(t, "carol", "team", nil)
	dave := alpha.agent(t, "dave", "team", nil)
	bob := beta.agent(t, "bob", "team", nil)
	_, asked := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "which port?"})
	cid := asked["correlation_id"].(string)
	dave.next(t, "which port?")
	if code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(dave.id), "message_id": cid, "to": bob.name + "@beta"}); code != 200 || out["outcome"] != "delegated" {
		t.Fatalf("forward = %d %+v", code, out)
	}
	carrier := bob.next(t, "which port?")["correlation_id"].(string)

	if code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(carol.id), "message": "found it"}); code != 200 {
		t.Fatalf("withdraw = %d %+v", code, out)
	}
	bob.next(t, "withdrawn by its asker")
	if !closedAs(beta, carrier, pullWithdrawn) || !closedAs(alpha, cid, pullCancelled) {
		t.Fatal("the ask and its carrier must be closed")
	}
	row, _ := alpha.store.GetOutbound(context.Background(), carrier)
	if row.CloseReason != pullWithdrawn || !row.Delivered {
		t.Fatalf("the carrier row = %+v", row)
	}
	carol.quiet(t, 200*time.Millisecond)
}

// An operator's cancel tells the asker who cancelled it and why.
func TestTheOperatorCancelsAnAskHeldOnAnotherMachine(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	res, err := alpha.h.cancelAsk(context.Background(), operator, cid, "out of scope")
	if err != nil || res.Notified["@"+bob.name+"@beta"] != "told_on_beta" {
		t.Fatalf("cancel = %+v, %v", res, err)
	}
	bob.next(t, "cancelled by the operator")
	asker.next(t, "cancelled by the operator] out of scope")
	bob.quiet(t, 150*time.Millisecond) // told once, there
	if !closedAs(beta, cid, pullCancelled) {
		t.Fatal("not closed there")
	}
	eventually(t, func() bool {
		row, _ := alpha.store.GetOutbound(context.Background(), cid)
		return row.CloseReason == pullCancelled && row.Delivered
	})
	asker.quiet(t, 200*time.Millisecond)
}

// A reassign pulls the ask back first and then moves it here; the new
// holder's answer reaches the asker.
func TestReassignMovesAnAskHeldOnAnotherMachine(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	erin := alpha.agent(t, "erin", "proj", nil)
	res, err := alpha.h.reassignAsk(context.Background(), operator, cid, erin.name, "erin owns it")
	if err != nil || res.Holder != erin.name {
		t.Fatalf("reassign = %+v, %v", res, err)
	}
	bob.next(t, "moved to another agent by the operator")
	erin.next(t, "what is 6*7?")
	if !closedAs(beta, cid, pullReassigned) {
		t.Fatal("not closed there")
	}
	if code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "42", "from_peer": string(erin.id)}); code != 200 {
		t.Fatalf("erin's ack = %d %+v", code, out)
	}
	asker.next(t, "42")
	row, _ := alpha.store.GetOutbound(context.Background(), cid)
	if row.CloseReason != pullReassigned || !row.Delivered {
		t.Fatalf("the row = %+v", row)
	}
}

// The answer and the withdrawal race, and the answer got there first: the
// withdrawal is refused, and the answer reaches the asker.
func TestAnAnswerThatGotThereFirstWinsOverAWithdrawal(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	// bob answers, and the news of it is lost on the way here.
	beta.h.remote.link.(*meshLink).lose = func(path string) bool { return path == "/remote/settled" }
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "42", "from_peer": string(bob.id)}); code != 200 {
		t.Fatalf("bob's ack = %d %+v", code, out)
	}
	if ask, _ := alpha.asks.Get(cid); ask.Closed {
		t.Fatal("the answer must not have arrived yet")
	}
	code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(asker.id), "message": "never mind"})
	if code != http.StatusConflict || out["error"] != "already_answered" || out["close_reason"] != "ack_with_msg" {
		t.Fatalf("withdraw after the answer = %d %+v", code, out)
	}
	asker.next(t, "] 42")
	if !closedAs(beta, cid, "ack_with_msg") {
		t.Fatal("the answer must stand there")
	}
	eventually(t, func() bool {
		row, _ := alpha.store.GetOutbound(context.Background(), cid)
		return row.CloseReason == "ack_with_msg" && row.Delivered
	})
}

// Only the target's own answer changes anything: every refusal the relay
// can send leaves the ask held there and open here, says why, and tells the
// holder nothing. A timeout says it may have been closed; a target that no
// longer has it closes it as lost.
func TestWhatTheRelayRefusesLeavesTheAskHeld(t *testing.T) {
	for _, c := range []struct {
		status int
		code   int
		err    string
	}{
		{http.StatusBadRequest, http.StatusBadGateway, "not_pulled_back"},
		{http.StatusForbidden, http.StatusBadGateway, "not_pulled_back"},
		{http.StatusNotFound, http.StatusBadGateway, "not_pulled_back"},
		{http.StatusConflict, http.StatusBadGateway, "not_pulled_back"},
		{http.StatusRequestEntityTooLarge, http.StatusBadGateway, "not_pulled_back"},
		{http.StatusTooManyRequests, http.StatusBadGateway, "not_pulled_back"},
		{http.StatusBadGateway, http.StatusBadGateway, "not_pulled_back"},
		{http.StatusGatewayTimeout, http.StatusGatewayTimeout, "pull_back_uncertain"},
	} {
		t.Run(fmt.Sprint(c.status), func(t *testing.T) {
			_, alpha, beta, asker, bob, cid := heldAsk(t)
			alpha.h.remote.link.(*meshLink).refuse = func(path string) int {
				if path == "/remote/cancel" {
					return c.status
				}
				return 0
			}
			code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(asker.id), "message": "never mind"})
			if code != c.code || out["error"] != c.err {
				t.Fatalf("withdraw = %d %+v, want %d %s", code, out, c.code, c.err)
			}
			detail := fmt.Sprint(out["detail"])
			if c.err == "not_pulled_back" && (!strings.Contains(detail, "stays held there") || !strings.Contains(detail, "refused")) {
				t.Fatalf("detail %q must say it stays held, and why", detail)
			}
			if c.err == "pull_back_uncertain" && !strings.Contains(detail, "may have been closed") {
				t.Fatalf("detail %q must not claim either outcome", detail)
			}
			if a, _ := alpha.asks.Get(cid); a.Closed {
				t.Fatal("closed here")
			}
			if b, _ := beta.asks.Get(cid); b.Closed {
				t.Fatal("closed there")
			}
			if row, _ := alpha.store.GetOutbound(context.Background(), cid); row.State == state.RemoteSettled {
				t.Fatalf("the row settled: %+v", row)
			}
			bob.quiet(t, 100*time.Millisecond)
		})
	}
	t.Run("lost", func(t *testing.T) {
		_, alpha, _, asker, _, cid := heldAsk(t)
		alpha.h.remote.link.(*meshLink).lose = func(path string) bool { return path == "/remote/cancel" }
		code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(asker.id), "message": "x"})
		if code != http.StatusGatewayTimeout || out["error"] != "pull_back_uncertain" {
			t.Fatalf("a lost cancel = %d %+v", code, out)
		}
	})
	t.Run("gone", func(t *testing.T) {
		_, alpha, _, asker, _, cid := heldAsk(t)
		alpha.h.remote.link.(*meshLink).refuse = func(path string) int {
			if path == "/remote/cancel" {
				return http.StatusGone
			}
			return 0
		}
		code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(asker.id), "message": "x"})
		if code != http.StatusGone || out["error"] != "result_lost" {
			t.Fatalf("a target without it = %d %+v", code, out)
		}
		eventually(t, func() bool {
			row, _ := alpha.store.GetOutbound(context.Background(), cid)
			return row.CloseReason == "result_lost"
		})
	})
}

// A target from before /remote/cancel is refused here, with no call made.
func TestAnOldTargetIsNeverSentACancel(t *testing.T) {
	mesh, alpha, beta, asker, _, cid := heldAsk(t)
	mesh.mu.Lock()
	mesh.old["beta"] = true
	mesh.mu.Unlock()
	var calls atomic.Int32
	alpha.h.remote.link.(*meshLink).refuse = func(path string) int {
		if path == "/remote/cancel" {
			calls.Add(1)
		}
		return 0
	}
	code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(asker.id), "message": "x"})
	if code != http.StatusConflict || out["error"] != "held_elsewhere" || !strings.Contains(fmt.Sprint(out["detail"]), "cannot withdraw it") || calls.Load() != 0 {
		t.Fatalf("withdraw from an old target = %d %+v, %d calls", code, out, calls.Load())
	}
	if b, _ := beta.asks.Get(cid); b.Closed {
		t.Fatal("closed there")
	}
}

// A reassign whose pull-back is refused moves nothing.
func TestAReassignThatCannotPullBackMovesNothing(t *testing.T) {
	_, alpha, _, _, bob, cid := heldAsk(t)
	erin := alpha.agent(t, "erin", "proj", nil)
	alpha.h.remote.link.(*meshLink).refuse = func(path string) int {
		if path == "/remote/cancel" {
			return http.StatusNotFound
		}
		return 0
	}
	if _, err := alpha.h.reassignAsk(context.Background(), operator, cid, erin.name, "x"); err == nil {
		t.Fatal("reassign went ahead")
	}
	erin.quiet(t, 150*time.Millisecond)
	bob.quiet(t, 50*time.Millisecond)
	if a, _ := alpha.asks.Get(cid); a.Closed || !strings.HasPrefix(string(a.ToPeerID), "remote:beta:") {
		t.Fatalf("the ask moved: %+v", a)
	}
}

// The target takes a cancel only from the ask's own source, for its own
// principal, at this store's epoch, with a pull-back reason; a second one
// closes nothing more.
func TestTheTargetTakesACancelOnlyFromItsSource(t *testing.T) {
	mesh, alpha, beta, asker, bob, cid := heldAsk(t)
	row, _ := alpha.store.GetOutbound(context.Background(), cid)
	call := func(from string, req remoteCancelRequest) (int, map[string]any) {
		body, _ := json.Marshal(req)
		status, raw, err := mesh.from(from).MachineRequest(context.Background(), "beta", http.MethodPost, "/remote/cancel", body)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]any{}
		_ = json.Unmarshal(raw, &out)
		return status, out
	}
	ok := remoteCancelRequest{ID: cid, From: row.From, StoreEpoch: row.StoreEpoch, Reason: pullWithdrawn, By: "@asker", Note: "x"}
	gamma := ok
	if code, _ := call("gamma", gamma); code != http.StatusForbidden {
		t.Fatalf("another machine's cancel = %d", code)
	}
	other := ok
	other.From.PeerID = "someone-else"
	if code, _ := call("alpha", other); code != http.StatusForbidden {
		t.Fatalf("another principal's cancel = %d", code)
	}
	stale := ok
	stale.StoreEpoch = "old-epoch"
	if code, _ := call("alpha", stale); code != http.StatusGone {
		t.Fatalf("a stale epoch's cancel = %d", code)
	}
	odd := ok
	odd.Reason = "ack"
	if code, _ := call("alpha", odd); code != http.StatusUnprocessableEntity {
		t.Fatalf("a cancel as an answer = %d", code)
	}
	if b, _ := beta.asks.Get(cid); b.Closed {
		t.Fatal("a refused cancel closed it")
	}
	bob.quiet(t, 100*time.Millisecond)

	for i := 0; i < 2; i++ {
		if code, out := call("alpha", ok); code != 200 || out["state"] != state.RemoteSettled || out["close_reason"] != pullWithdrawn {
			t.Fatalf("cancel %d = %d %+v", i, code, out)
		}
	}
	bob.next(t, "withdrawn by its asker")
	bob.quiet(t, 150*time.Millisecond)
	asker.quiet(t, 50*time.Millisecond)
}

// The target closed it for a pull-back this machine never finished (it
// restarted between the two): the settlement closes the ask here, quietly
// for a withdrawal, which its asker made, and with a word for a cancel.
func TestAPullBackThisMachineNeverFinishedStillCloses(t *testing.T) {
	for _, c := range []struct{ reason, heard string }{{pullWithdrawn, ""}, {pullCancelled, "cancelled] gone"}} {
		t.Run(c.reason, func(t *testing.T) {
			mesh, alpha, _, asker, bob, cid := heldAsk(t)
			row, _ := alpha.store.GetOutbound(context.Background(), cid)
			body, _ := json.Marshal(remoteCancelRequest{ID: cid, From: row.From, StoreEpoch: row.StoreEpoch, Reason: c.reason, By: "@x", Note: "gone"})
			if status, raw, err := mesh.from("alpha").MachineRequest(context.Background(), "beta", http.MethodPost, "/remote/cancel", body); err != nil || status != 200 {
				t.Fatalf("cancel = %d %s %v", status, raw, err)
			}
			bob.next(t, "Stop work on it")
			eventually(t, func() bool {
				return closedAs(alpha, cid, map[string]string{pullWithdrawn: pullCancelled, pullCancelled: pullCancelled}[c.reason])
			})
			if c.heard == "" {
				asker.quiet(t, 200*time.Millisecond)
			} else {
				asker.next(t, c.heard)
			}
			eventually(t, func() bool {
				row, _ := alpha.store.GetOutbound(context.Background(), cid)
				return row.CloseReason == c.reason && row.Delivered
			})
		})
	}
}

// A nudge does not pull an ask back: it is refused while held there.
func TestANudgeCannotReachAnAskHeldElsewhere(t *testing.T) {
	_, alpha, beta, _, bob, cid := heldAsk(t)
	_, err := alpha.h.nudgeAsk(context.Background(), operator, cid, "still there?")
	var re *routeError
	if !errors.As(err, &re) || re.status != http.StatusConflict || !strings.Contains(fmt.Sprint(re.detail), "held_elsewhere") {
		t.Fatalf("nudge = %v, want 409 held_elsewhere", err)
	}
	if b, _ := beta.asks.Get(cid); b.Closed {
		t.Fatal("a nudge closed it there")
	}
	bob.quiet(t, 100*time.Millisecond)
}
