package birthcert

import (
	"os"
	"path/filepath"
	"testing"
)

func TestACertificateIsFoundByItsAgentsPidOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Write("antigravity", 42, "daemon", map[string]any{"nonce": "a"}); err != nil {
		t.Fatal(err)
	}
	if err := Write("antigravity", 42, "pane7", map[string]any{"nonce": "b"}); err != nil {
		t.Fatal(err)
	}
	if err := Write("claude-code", 42, "daemon", map[string]any{"nonce": "c"}); err != nil {
		t.Fatal(err)
	}
	if got := ForPID("antigravity", 42); len(got) != 2 {
		t.Fatalf("pid 42: %v", got)
	}
	if got := ForPID("antigravity", 4); len(got) != 0 {
		t.Fatalf("pid 4 sees %v", got)
	}
	info, err := os.Stat(filepath.Join(Dir(), "birth-antigravity-42-daemon.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", info, err)
	}
}

func TestACertificateNeedsAnAgentPid(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if Write("antigravity", 0, "daemon", map[string]any{"nonce": "a"}) == nil {
		t.Fatal("pid 0 was accepted")
	}
	if Write("antigravity", 7, "daemon", nil) == nil {
		t.Fatal("no certificate was accepted")
	}
}

func TestABackendNameCannotLeaveTheDirectory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Write("../x/y", 9, "daemon", map[string]any{"nonce": "a"}); err != nil {
		t.Fatal(err)
	}
	if got := ForPID("../x/y", 9); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	if _, err := os.Stat(filepath.Join(Dir(), "birth-..-x-y-9-daemon.json")); err != nil {
		t.Fatal(err)
	}
}
