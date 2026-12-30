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

// A place is runtime evidence only while it runs a program: a rex block whose
// program exited (root pid 0) is none (#1496 review).
func TestMainRunningPlaceIsEvidence(t *testing.T) {
	block := "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	p := &proto.Peer{PeerID: "repow-1-rex", PaneID: &block}
	for root, want := range map[int]bool{0: false, 7: true} {
		probe := realPaneProbe{probe: func(proto.Pane) (*service.PlaceEvidence, error) {
			return &service.PlaceEvidence{Kind: "rex", RootPID: root}, nil
		}}
		if has, err := probe.HasRuntimeEvidence(p); has != want || err != nil {
			t.Fatalf("root pid %d: evidence = %v %v, want %v", root, has, err, want)
		}
	}
}
