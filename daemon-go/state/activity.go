package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

// InsertActivity preserves the first server timestamp and payload. The caller
// must fan out only Inserted; errors, duplicates and conflicts never publish.
func (s *Store) InsertActivity(ctx context.Context, e peer.Event) (string, error) {
	if e.EventID == "" || e.Type != proto.ActivityEvent || e.Timestamp.IsZero() {
		return "", errors.New("invalid activity event")
	}
	payload, err := json.Marshal(e.Payload)
	if err != nil {
		return "", err
	}
	if len(payload) > proto.ActivityLimit+4096 {
		return "", errors.New("activity payload bounds")
	}
	result, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO events(event_id,type,timestamp,peer_id,peer_name,session_id,turn_id,payload_json) VALUES(?,?,?,?,?,?,?,?)`,
		e.EventID, e.Type, formatTS(e.Timestamp), string(e.PeerID), string(e.PeerName), string(e.SessionID), e.Payload["turn_id"], string(payload))
	if err != nil {
		return "", fmt.Errorf("insert activity: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 1 {
		s.maybeSweep()
		return "inserted", nil
	}
	var typ, prior string
	if err = s.db.QueryRowContext(ctx, `SELECT type,payload_json FROM events WHERE event_id=?`, e.EventID).Scan(&typ, &prior); err != nil {
		return "", err
	}
	// Peer IDs are locators and may change on reconnect; durable identity lives
	// in the immutable payload. A changed locator does not renew/rewrite a row.
	if typ == e.Type && prior == string(payload) {
		return "duplicate", nil
	}
	return "conflict", nil
}

func (s *Store) RetainedActivity(ctx context.Context, id string, cutoff time.Time) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE event_id=? AND type=? AND timestamp>=?`, id, proto.ActivityEvent, formatTS(cutoff)).Scan(&n)
	return n > 0, err
}
