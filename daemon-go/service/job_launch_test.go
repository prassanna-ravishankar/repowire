package service

import (
	"context"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

func TestCodexRegistrationCommandNativePrompt(t *testing.T) {
	warmup := "Register only; the job's request comes later."
	for _, tc := range []struct {
		base     string
		existing bool
	}{
		{base: "codex --dangerously-bypass-approvals-and-sandbox"},
		{base: `env LABEL='two words' '/opt/my tools/codex' -m 'model name' -c features.foo=true`},
		{base: `codex resume 'runtime id'`},
		{base: `codex resume 'runtime id' --`},
		{base: `codex --`},
		{base: `codex -- ''`},
		{base: `codex resume session ''`},
		{base: `codex 'configured prompt'`, existing: true},
		{base: `codex -- 'literal -c check_for_update_on_startup=false'`, existing: true},
		{base: `codex resume session 'configured prompt'`, existing: true},
		{base: `codex 'literal $VAR; not expansion'`, existing: true},
		{base: `codex '{-c,check_for_update_on_startup=false}'`, existing: true},
		{base: `codex "literal {a,b} (group) ~home"`, existing: true},
		{base: `codex '#literal'`, existing: true},
		{base: `codex "#literal"`, existing: true},
		{base: `codex -c 'features={foo=true,bar=false}'`},
	} {
		t.Run(tc.base, func(t *testing.T) {
			got, err := codexRegistrationCommand(tc.base, warmup)
			if err != nil {
				t.Fatal(err)
			}
			if tc.existing {
				if got != tc.base {
					t.Fatal("configured prompt changed", got)
				}
			} else {
				words, _ := splitShellWords(got)
				original, _ := splitShellWords(tc.base)
				for i, word := range original {
					if word.Value != "" && words[i] != word {
						t.Fatalf("configured argument/quoting changed: %q", got)
					}
				}
				if words[len(words)-1].Value != warmup {
					t.Fatal("wrong native prompt", got)
				}
				if strings.Count(got, ShellQuote(warmup)) != 1 {
					t.Fatal("duplicate warmup", got)
				}
			}
			svc := NewSpawnService(nil, nil, nil, nil)
			svc.codexOnHooks = func() bool { return false }
			if err := svc.CheckCodexLaunch(got, "fixture final command"); err != nil {
				t.Fatalf("native prompt broke shared-server contract: %v", err)
			}
		})
	}
}
func TestCodexRegistrationCommandRejectsAmbiguity(t *testing.T) {
	for _, s := range []string{"", "codex 'unterminated", "codex first second", "codex resume", "codex resume --last", "codex resume id first second", "codex exec", "codex --unknown value", "codex --image photo.png", "codex -m", `codex "$DYNAMIC"`, "codex $PROMPT", "codex && other", "codex *.txt", "codex {-c,check_for_update_on_startup=false}", "codex {first,second}", "codex (group)", "codex ~user", "codex mcp", "codex #comment"} {
		if _, err := codexRegistrationCommand(s, "register"); err == nil {
			t.Fatalf("accepted ambiguous %q", s)
		}
	}
}
func TestFreshCodexJobUsesOnlyRegistrationWarmup(t *testing.T) {
	ctx := context.Background()
	store := scStore(t)
	path := t.TempDir()
	circle := "mesh"
	pane := "%42"
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "startup fixture", Circle: &circle, Request: map[string]any{"execution": map[string]any{"target": map[string]any{"path": path, "backend": "codex"}, "process_scope": "per_fire", "continuity": "fresh", "prompt": map[string]any{"body": "BUSINESS MUST WAIT FOR OWNERSHIP"}}}})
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
	words, _ := splitShellWords(spawn.last.Command)
	warmup := "Repowire spawned this session for a durable job. Please register with the mesh; the job request will arrive as an ask."
	if words[len(words)-1].Value != warmup || strings.Contains(spawn.last.Command, "BUSINESS") || spawn.last.Message == nil || *spawn.last.Message != warmup {
		t.Fatal("job payload or duplicate warmup delivery changed", spawn.last)
	}
	if acquired.Peer.PeerID != peer.PeerID || acquired.ReleaseHandle == nil || acquired.Strategy != "spawned_peer" {
		t.Fatal("owned acquisition gates lost")
	}
	svc := NewSpawnService(nil, nil, nil, nil)
	svc.codexOnHooks = func() bool { return false }
	if err := svc.CheckCodexLaunch(spawn.last.Command, "fixture"); err != nil {
		t.Fatal(err)
	}
}
