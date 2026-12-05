package service

import (
	"context"
	"reflect"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

func TestUnattendedJobCommand(t *testing.T) {
	for _, command := range []string{
		"codex --dangerously-bypass-approvals-and-sandbox",
		`env LABEL='two words' '/opt/my tools/codex' --model 'model name' -c 'tools.value={"x":"a b"}'`,
		`codex -c check_for_update_on_startup=true --config 'other="unchanged"'`,
		`codex resume 'runtime id' 'quoted prompt'`,
		`codex --model test -- 'literal -c data'`,
	} {
		t.Run(command, func(t *testing.T) {
			got, err := unattendedJobCommand(command, proto.AgentCodex)
			if err != nil {
				t.Fatal(err)
			}
			before, ok := splitShellWords(command)
			if !ok {
				t.Fatal("fixture invalid")
			}
			after, _ := splitShellWords(got)
			end := endOfOptions(before, programIndex(before)+1)
			if after[end].Value != "-c" || after[end+1].Value != "check_for_update_on_startup=false" {
				t.Fatal(got)
			}
			original := append(append([]shellWord{}, after[:end]...), after[end+2:]...)
			if !reflect.DeepEqual(before, original) {
				t.Fatalf("configured args/quoting changed: %q", got)
			}
		})
	}
	for _, command := range []string{"", "env X=y", "codex 'unterminated"} {
		if _, err := unattendedJobCommand(command, proto.AgentCodex); err == nil {
			t.Fatalf("accepted %q", command)
		}
	}
	original := `claude --model 'two words'`
	got, err := unattendedJobCommand(original, proto.AgentClaudeCode)
	if err != nil || got != original {
		t.Fatal("other backend changed")
	}
}

func TestFreshCodexJobSuppressesUpdateBeforeOwnedRegistration(t *testing.T) {
	ctx := context.Background()
	store := scStore(t)
	path := t.TempDir()
	circle := "mesh"
	pane := "%42"
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "startup fixture", Circle: &circle, Request: map[string]any{"execution": map[string]any{"target": map[string]any{"path": path, "backend": "codex"}, "process_scope": "per_fire", "continuity": "fresh"}}})
	if err != nil {
		t.Fatal(err)
	}
	peer := &proto.Peer{PeerID: "repow-worker", DisplayName: "worker", Path: path, Backend: proto.AgentCodex, Circle: circle, Status: proto.StatusOnline, PaneID: &pane}
	reg := &scRegistry{peers: []*proto.Peer{peer}, byPane: map[string]*proto.Peer{pane: peer}}
	spawn := &scSpawner{command: "codex --dangerously-bypass-approvals-and-sandbox", pane: pane}
	acquired, err := NewSessionControl(reg, spawn, store).AcquireExecutorForWork(ctx, work, map[string]any{"path": path, "backend": "codex"}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if spawn.last.Command != "codex --dangerously-bypass-approvals-and-sandbox -c 'check_for_update_on_startup=false'" {
		t.Fatal(spawn.last.Command)
	}
	if acquired.Peer.PeerID != peer.PeerID || acquired.ReleaseHandle == nil || acquired.OperationID == "" || acquired.Strategy != "spawned_peer" {
		t.Fatal("owned runtime acquisition gates lost")
	}
	if spawn.last.Message == nil || *spawn.last.Message != "Repowire spawned this session for a durable job. Please register with the mesh; the job request will arrive as an ask." {
		t.Fatal("business request leaked into startup")
	}
}
