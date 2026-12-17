package hub

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// A spawn's container: an explicit choice is checked and kept; rex is
// inferred only from a rex block a live registered peer holds and rex reads
// live, never from the spawner's environment alone (#1557).
func TestSpawnContainer(t *testing.T) {
	const block, other = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "block:02b38fc0-9b1c-7bfd-a451-19f8447bbcd0"
	rexDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(rexDir, "rex"), []byte("#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = whoami ] && echo '{\"endpoint\":\"unix:///run/rex/test-restart.sock\"}' && exit 0; done\nexit 2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", rexDir)
	service.ResetRexServerAddress()
	t.Cleanup(service.ResetRexServerAddress)
	socket := service.RexServerAddress()
	if socket != "unix:///run/rex/test-restart.sock" {
		t.Fatalf("rex server %q", socket)
	}
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	rt := &fakeRuntime{evidence: map[string]*service.PlaceEvidence{block: {Kind: "rex", PlaceID: block, RootPID: 900}}}
	pane := block
	spawner := &proto.Peer{PeerID: "repow-mesh-lead", DisplayName: "lead", Status: proto.StatusOnline, PaneID: &pane, TmuxSocket: &socket}
	// Circles' live agents: all in tmux, all in rex, split across both,
	// only offline, and one on another host.
	member := func(id, circle, place string, status proto.PeerStatus, machine string) *proto.Peer {
		return &proto.Peer{PeerID: proto.PeerID(id), Circle: circle, Status: status, PaneID: &place, Machine: machine}
	}
	reg := &restartRegistry{fakeSpawnRegistry: fakeSpawnRegistry{peers: []*proto.Peer{spawner,
		member("t1", "tmuxc", "%5", proto.StatusOnline, "test-host"),
		member("r1", "rexc", other, proto.StatusBusy, "test-host"),
		member("m1", "mixed", "%6", proto.StatusOnline, "test-host"),
		member("m2", "mixed", other, proto.StatusOnline, "test-host"),
		member("g1", "gone", other, proto.StatusOffline, "test-host"),
		member("f1", "far", other, proto.StatusOnline, "other-host"),
	}}}
	h := &Hub{}
	h.WithSpawn(service.NewSpawnService(rt, service.NewFileOwnership("test-host", rt.Probe), nil, nil), reg, nil, "test-host", proto.CircleBoundarySession)

	claude, agy := proto.AgentClaudeCode, proto.AgentType("antigravity")
	for _, tc := range []struct {
		name     string
		req      SpawnRequest
		backend  proto.AgentType
		boundary proto.CircleBoundary
		want     string
		refused  string
	}{
		{"explicit rex", SpawnRequest{Container: "rex"}, claude, proto.CircleBoundarySession, "rex", ""},
		{"explicit tmux from a rex block", SpawnRequest{Container: "tmux", SourcePane: block}, claude, proto.CircleBoundarySession, "tmux", ""},
		{"unknown", SpawnRequest{Container: "docker"}, claude, proto.CircleBoundarySession, "", "invalid_container"},
		{"daemon child", SpawnRequest{Container: "rex"}, agy, proto.CircleBoundarySession, "", "container_unsupported"},
		{"window beside a tmux pane", SpawnRequest{Container: "rex", SourcePane: "%3"}, claude, proto.CircleBoundaryWindow, "", "container_mismatch"},
		{"tmux window circle, no source pane", SpawnRequest{Container: "rex", Circle: "window-7"}, claude, proto.CircleBoundaryWindow, "", "container_mismatch"},
		{"rex window circle, no source pane", SpawnRequest{Container: "tmux", Circle: "window-01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"}, claude, proto.CircleBoundaryWindow, "", "container_mismatch"},
		{"rex window circle, rex", SpawnRequest{Container: "rex", Circle: "window-01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"}, claude, proto.CircleBoundaryWindow, "rex", ""},
		{"from a proven rex block", SpawnRequest{SourcePane: block, FromPeer: "repow-mesh-lead"}, claude, proto.CircleBoundarySession, "rex", ""},
		{"from a proven rex block, unnamed spawner", SpawnRequest{SourcePane: block}, claude, proto.CircleBoundarySession, "rex", ""},
		{"block no peer holds (env only)", SpawnRequest{SourcePane: other}, claude, proto.CircleBoundarySession, "", ""},
		{"spawner is another peer", SpawnRequest{SourcePane: block, FromPeer: "someone-else"}, claude, proto.CircleBoundarySession, "", ""},
		{"spawner named by a display name", SpawnRequest{SourcePane: block, FromPeer: "lead"}, claude, proto.CircleBoundarySession, "", ""},
		// A backend fork's source pane is the source peer's, not the caller's.
		{"backend fork from a rex peer", SpawnRequest{SourcePane: block, fork: true}, claude, proto.CircleBoundarySession, "", ""},
		{"from a tmux pane", SpawnRequest{SourcePane: "%3"}, claude, proto.CircleBoundarySession, "", ""},
		// The circle's live agents decide when they agree, before the
		// spawner's block; a split circle falls through to it.
		{"tmux circle, spawner in rex", SpawnRequest{Circle: "tmuxc", SourcePane: block}, claude, proto.CircleBoundarySession, "tmux", ""},
		{"rex circle", SpawnRequest{Circle: "rexc"}, claude, proto.CircleBoundarySession, "rex", ""},
		{"explicit tmux into a rex circle", SpawnRequest{Circle: "rexc", Container: "tmux"}, claude, proto.CircleBoundarySession, "tmux", ""},
		{"split circle, spawner in rex", SpawnRequest{Circle: "mixed", SourcePane: block}, claude, proto.CircleBoundarySession, "rex", ""},
		{"split circle", SpawnRequest{Circle: "mixed"}, claude, proto.CircleBoundarySession, "", ""},
		{"circle only offline", SpawnRequest{Circle: "gone"}, claude, proto.CircleBoundarySession, "", ""},
		{"circle on another host", SpawnRequest{Circle: "far"}, claude, proto.CircleBoundarySession, "", ""},
		{"rex circle, a backend rex cannot run", SpawnRequest{Circle: "rexc"}, proto.AgentPi, proto.CircleBoundarySession, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := h.spawnContainer(context.Background(), tc.req, tc.backend, tc.boundary)
			if tc.refused != "" {
				se, ok := err.(*service.SpawnError)
				if !ok || se.Status != http.StatusUnprocessableEntity || se.Detail.(map[string]any)["error"] != tc.refused {
					t.Fatalf("err = %v, want 422 %s", err, tc.refused)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("container %q err %v, want %q", got, err, tc.want)
			}
		})
	}

	// An offline holder, or a block rex no longer reads, is no evidence.
	spawner.Status = proto.StatusOffline
	if got, _ := h.spawnContainer(context.Background(), SpawnRequest{SourcePane: block}, claude, proto.CircleBoundarySession); got != "" {
		t.Fatalf("offline holder inferred %q", got)
	}
	spawner.Status = proto.StatusOnline
	delete(rt.evidence, block)
	if got, _ := h.spawnContainer(context.Background(), SpawnRequest{SourcePane: block}, claude, proto.CircleBoundarySession); got != "" {
		t.Fatalf("a block rex does not read inferred %q", got)
	}
}
