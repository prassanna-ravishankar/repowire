package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A record from before #1399 names no tmux server. While tmux says no server
// runs, its pane is gone, not unanswered, so a kill is not held retryable
// until a server starts; a discovery that got no answer still reads
// unanswered (#1513).
func TestALegacyRecordWithNoTmuxServerIsGone(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	prevSocket, prevUnread := LocalServerSocket, LocalServerUnread
	t.Cleanup(func() { LocalServerSocket, LocalServerUnread = prevSocket, prevUnread })
	LocalServerSocket = func() string { return "" }

	probed := 0
	probe := func(pane proto.Pane) (*PlaceEvidence, error) {
		probed++
		return nil, fmt.Errorf("the tmux server of %s is not recorded", pane.ID)
	}
	own := NewFileOwnership("test-host", probe)
	path := t.TempDir()
	own.Record(OwnershipRecord{PaneID: "%5", Path: path, Backend: string(proto.AgentClaudeCode), Circle: "1",
		Role: string(proto.RoleAgent), TmuxSession: "1:work"})
	p := &proto.Peer{PeerID: "repow-1-legacy", Path: path, Backend: proto.AgentClaudeCode, Circle: "1", Role: proto.RoleAgent}

	LocalServerUnread = func() error { return nil } // tmux said no server runs
	if v := own.ValidateForPeer(p); v.OK || v.Unanswered != nil || probed != 0 {
		t.Fatalf("no server running: %+v (probed %d), want gone without a read", v, probed)
	}
	LocalServerUnread = func() error { return errors.New("tmux timed out") }
	if v := own.ValidateForPeer(p); v.Unanswered == nil {
		t.Fatalf("discovery unanswered: %+v, want unanswered", v)
	}
}
