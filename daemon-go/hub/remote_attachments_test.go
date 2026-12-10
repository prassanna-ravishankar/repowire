package hub

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/state"
)

// Pins for #1134: today only text crosses machines. An ask carrying
// attachments to a peer on another machine is refused before anything is
// recorded or sent.
func TestCrossMachineAskWithAttachmentsIsRefusedToday(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)

	status, out := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "see file", "attachments": []map[string]any{{"name": "a.txt"}}})
	if status != http.StatusUnprocessableEntity || out["correlation_id"] != nil {
		t.Fatalf("ask with attachments across machines = %d %v", status, out)
	}
	bob.quiet(t, 200*time.Millisecond)
	if rows, _ := alpha.store.UnsettledOutbound(context.Background()); len(rows) != 0 {
		t.Fatalf("alpha recorded %+v", rows)
	}
}

// A note to the human from a machine that is not home goes home, unless it
// carries attachments: then it stays in this machine's own inbox.
func TestNoteToTheHumanWithAttachmentsStaysOnThisMachineToday(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil)
	if code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "screenshot", "attachments": []map[string]any{{"name": "a.png"}}}); code != http.StatusOK {
		t.Fatalf("note with attachments = %d %+v", code, out)
	}
	waitInbox(t, beta, func(it state.InboxItem) bool { return it.Text == "screenshot" })
	time.Sleep(200 * time.Millisecond)
	items, _ := alpha.store.ListInbox(context.Background(), state.InboxFilter{})
	for _, it := range items {
		if it.Text == "screenshot" {
			t.Fatalf("a note with attachments went home: %+v", it)
		}
	}
}
