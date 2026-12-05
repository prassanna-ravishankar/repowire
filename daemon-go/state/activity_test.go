package state

import (
	"context"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

func TestActivityInsertFirstAdmission(t *testing.T) {
	s := newTempStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	e := peer.Event{EventID: "act-fixed", Type: proto.ActivityEvent, Timestamp: at, PeerID: "p", SessionID: "s", Payload: map[string]any{"turn_id": "t", "output": "private"}}
	if r, err := s.InsertActivity(ctx, e); err != nil || r != "inserted" {
		t.Fatal(r, err)
	}
	s.Close()
	reopened, openErr := NewStore(s.path)
	if openErr != nil {
		t.Fatal(openErr)
	}
	s = reopened
	t.Cleanup(func() { s.Close() })
	e.Timestamp = at.Add(time.Hour)
	if r, err := s.InsertActivity(ctx, e); err != nil || r != "duplicate" {
		t.Fatal(r, err)
	}
	var stamp string
	s.db.QueryRow(`SELECT timestamp FROM events WHERE event_id=?`, e.EventID).Scan(&stamp)
	if stamp != formatTS(at) {
		t.Fatal("duplicate renewed timestamp", stamp)
	}
	e.Payload["output"] = "different"
	if r, err := s.InsertActivity(ctx, e); err != nil || r != "conflict" {
		t.Fatal(r, err)
	}
	rows, err := s.LoadRecentEvents(ctx, 10)
	if err != nil || len(rows) != 1 || rows[0]["output"] != "private" {
		t.Fatal(rows, err)
	}
	exported, err := s.EventsOfTypes(ctx, proto.ActivityEvent)
	if err != nil || len(exported) != 0 {
		t.Fatal("private activity exported", exported, err)
	}
	if _, err = s.Sweep(ctx, RetentionPolicy{Content: time.Hour, Records: 24 * time.Hour}, at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, err = s.LoadRecentEvents(ctx, 10)
	if err != nil || len(rows) != 0 {
		t.Fatal("retention kept activity", rows, err)
	}
}
func TestActivityInsertClosedDB(t *testing.T) {
	s := newTempStore(t)
	s.Close()
	if _, err := s.InsertActivity(context.Background(), peer.Event{EventID: "act-fixed", Type: proto.ActivityEvent, Timestamp: time.Now(), Payload: map[string]any{}}); err == nil {
		t.Fatal("write failure hidden")
	}
}
