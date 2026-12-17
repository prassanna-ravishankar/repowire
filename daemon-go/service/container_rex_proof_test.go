package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// fakeRexBin installs a rex on $REX_BIN_DIR answering block inspection from
// rexcmd's fixtures, and whoami from the file it returns (empty: whoami
// fails as with no reachable server).
func fakeRexBin(t *testing.T) (whoami string) {
	t.Helper()
	dir := t.TempDir()
	view, _ := os.ReadFile("../rexcmd/testdata/session.json")
	proc, _ := os.ReadFile("../rexcmd/testdata/process.json")
	for name, body := range map[string][]byte{"view.json": view, "proc.json": proc, "who.json": nil} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
d="` + dir + `"
for a in "$@"; do
  case "$a" in
    whoami) [ -s "$d/who.json" ] || { echo "Error: no Rex server is running" >&2; exit 1; }; cat "$d/who.json"; exit 0;;
    inspect) cat "$d/view.json"; exit 0;;
    process) cat "$d/proc.json"; exit 0;;
  esac
done
echo "Error: unexpected call: $*" >&2; exit 2
`
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
	return filepath.Join(dir, "who.json")
}

// Without a verified rex server instance there is no evidence and no
// destructive proof, whatever proof the block earned before: kill and
// restart refuse with that reason, even for a block this daemon spawned and
// marked while rex still answered (Codex review of #1487: a restored block
// under an unknown epoch, with no agent pid to contain).
func TestNoRexServerIdentityNoDestructiveProof(t *testing.T) {
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	who := fakeRexBin(t)
	if err := os.WriteFile(who, []byte(`{"endpoint":"`+server+`","started_at":"2026-12-17T00:28:32.321815Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rexServer.Lock()
	rexServer.address = ""
	rexServer.Unlock()
	t.Cleanup(func() { rexServer.Lock(); rexServer.address = ""; rexServer.Unlock() })
	plug := NewRexContainer()
	if ev := plug.Probe(block); ev == nil || ev.Epoch == 0 || ev.RootPID == 0 {
		t.Fatalf("a verified server's block: %+v", ev)
	}
	own := NewFileOwnership("test-host", plug.Probe)
	svc := NewSpawnService(plug, own, nil, nil)
	own.MarkSpawned(LocalPane(block))
	if !own.IsSpawned(LocalPane(block)) {
		t.Fatal("the mark did not hold while rex answered")
	}

	if err := os.WriteFile(who, nil, 0o600); err != nil { // whoami fails; inspect still answers
		t.Fatal(err)
	}
	if ev := plug.Probe(block); ev != nil {
		t.Fatalf("no server identity, yet evidence: %+v", ev)
	}
	socket := server
	peer := &proto.Peer{PeerID: "repow-x", PaneID: &[]string{block}[0], TmuxSocket: &socket}
	proof := svc.DestructivePaneProof(NewProcessControl(), peer)
	if proof.OK || proof.ErrCode != "rex_server_identity_unavailable" || !strings.Contains(proof.Hint, "rex server identity unavailable") {
		t.Fatalf("proof without a server identity: %+v", proof)
	}
}
