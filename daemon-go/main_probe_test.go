package main

import (
	"errors"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// A peer that never recorded its tmux server is read on the daemon's: with
// none running its pane is gone, as before; when tmux gave no answer about
// which server is the daemon's, nothing is known (#1496 review).
func TestALegacyPaneOnAnUnknownServerIsNoEvidenceOnlyWhenTmuxSaidSo(t *testing.T) {
	pane := "%4"
	p := &proto.Peer{PeerID: "repow-1-legacy", PaneID: &pane}
	socket, unread := service.LocalServerSocket, service.LocalServerUnread
	t.Cleanup(func() { service.LocalServerSocket, service.LocalServerUnread = socket, unread })
	service.LocalServerSocket = func() string { return "" }
	service.LocalServerUnread = func() error { return nil }
	if has, err := (realPaneProbe{}).HasRuntimeEvidence(p); has || err != nil {
		t.Fatalf("no daemon server = %v %v, want no evidence", has, err)
	}
	silent := errors.New("tmux did not say which server is the daemon's: signal: killed")
	service.LocalServerUnread = func() error { return silent }
	if _, err := (realPaneProbe{}).HasRuntimeEvidence(p); !errors.Is(err, silent) {
		t.Fatalf("no answer = %v, want the non-answer", err)
	}
}
