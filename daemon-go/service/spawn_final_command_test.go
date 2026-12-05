package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

type finalCommandContainer struct {
	placementTmux
	calls   int
	command string
	env     map[string]string
}

func (c *finalCommandContainer) Launch(cfg SpawnConfig) (SpawnResult, error) {
	c.calls++
	c.command = cfg.Command
	c.env = cfg.Env
	return SpawnResult{}, nil
}

func TestSpawnChecksFinalCodexCommandBeforeContainer(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		env           map[string]string
		reject        bool
	}{
		{name: "supported", command: "codex --model test -c features.foo=true"},
		{name: "startup update override", command: "codex -c check_for_update_on_startup=false", reject: true},
		{name: "update true", command: "codex --config=check_for_update_on_startup=true", reject: true},
		{name: "attached update", command: "codex -ccheck_for_update_on_startup=false", reject: true},
		{name: "unsafe profile", command: "codex -p private", reject: true},
		{name: "private server", command: "codex --no-daemon", reject: true},
		{name: "launch environment", command: "codex", env: map[string]string{"CODEX_EXEC_SERVER_URL": "ws://fixture.invalid"}, reject: true},
		{name: "positional prompt", command: "codex -- '-c check_for_update_on_startup=false'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
				t.Fatal(err)
			}
			container := &finalCommandContainer{}
			svc := NewSpawnService(container, nil, map[proto.AgentType]string{proto.AgentCodex: "codex"}, []string{root})
			svc.codexOnHooks = func() bool { return false }
			base, err := svc.ResolveCommand(proto.AgentCodex, nil)
			if err != nil || base != "codex" {
				t.Fatalf("safe base: %q %v", base, err)
			}
			_, err = svc.Spawn(SpawnConfig{Path: root, Circle: "mesh", Backend: proto.AgentCodex, Command: tc.command, Env: tc.env})
			if tc.reject {
				if !IsCodexEmbeddedRefusal(err) || container.calls != 0 {
					t.Fatalf("unsafe final command reached launch: calls=%d err=%v", container.calls, err)
				}
			} else if err != nil || container.calls != 1 || container.command != tc.command {
				t.Fatalf("supported command changed: calls=%d cmd=%q err=%v", container.calls, container.command, err)
			}
		})
	}
}

func TestSpawnFinalGuardKeepsOtherBackendAndHooksPolicy(t *testing.T) {
	root := t.TempDir()
	container := &finalCommandContainer{}
	svc := NewSpawnService(container, nil, map[proto.AgentType]string{proto.AgentCodex: "codex"}, []string{root})
	svc.codexOnHooks = func() bool { return true }
	if _, err := svc.Spawn(SpawnConfig{Path: root, Circle: "mesh", Backend: proto.AgentCodex, Command: "codex -p work"}); err != nil {
		t.Fatal(err)
	}
	svc.codexOnHooks = func() bool { return false }
	if _, err := svc.Spawn(SpawnConfig{Path: root, Circle: "mesh", Backend: proto.AgentClaudeCode, Command: "claude -p prompt"}); err != nil {
		t.Fatal(err)
	}
	if container.calls != 2 {
		t.Fatal("existing transport/backend policy changed")
	}
}
