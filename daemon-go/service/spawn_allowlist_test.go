package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// caseInsensitive reports whether dir's volume finds a name in another case.
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe")
	if err := os.Mkdir(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(probe)
	_, err := os.Stat(filepath.Join(dir, "caseprobe"))
	return err == nil
}

// An allowed root spelled in another case than the spawn path holds it on a
// case-insensitive volume: it is the same directory (#1458).
func TestAnAllowedRootHoldsItsCaseAliases(t *testing.T) {
	base := NormPath(t.TempDir())
	if !caseInsensitive(t, base) {
		t.Skip("volume is case-sensitive")
	}
	root := filepath.Join(base, "App")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := NewSpawnService(nil, nil, map[proto.AgentType]string{"claude-code": "claude"}, []string{root})
	for path, want := range map[string]string{
		filepath.Join(base, "app"):        root,
		filepath.Join(base, "app", "sub"): filepath.Join(root, "sub"),
		filepath.Join(base, "APP", "Sub"): filepath.Join(root, "sub"),
	} {
		// The path comes back as the disk spells it (the case getcwd
		// reports), so a spawn's hints and its runtime's working directory
		// name it alike.
		if got, err := s.ValidatePath(path); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", path, got, err, want)
		}
	}
}

// Distinct directories stay distinct: a sibling, a name the root is a prefix
// of, and the root's parent are refused.
func TestAnAllowedRootRefusesOtherDirectories(t *testing.T) {
	base := NormPath(t.TempDir())
	root := filepath.Join(base, "App")
	for _, dir := range []string{root, filepath.Join(base, "Apple"), filepath.Join(base, "Other")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := NewSpawnService(nil, nil, map[proto.AgentType]string{"claude-code": "claude"}, []string{root})
	for _, path := range []string{filepath.Join(base, "Apple"), filepath.Join(base, "Other"), base} {
		if _, err := s.ValidatePath(path); err == nil || !strings.Contains(err.Error(), "allowed_paths") {
			t.Errorf("%s: %v, want refused", path, err)
		}
	}
	if _, err := s.ValidatePath(root); err != nil {
		t.Errorf("the root itself: %v", err)
	}
}

// On a case-sensitive volume two spellings are two directories: the alias is
// refused. Run where the temp volume is case-sensitive (Linux CI).
func TestACaseAliasOnACaseSensitiveVolumeIsAnotherDirectory(t *testing.T) {
	base := NormPath(t.TempDir())
	if caseInsensitive(t, base) {
		t.Skip("volume is case-insensitive")
	}
	root, alias := filepath.Join(base, "App"), filepath.Join(base, "app")
	for _, dir := range []string{root, alias} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := NewSpawnService(nil, nil, map[proto.AgentType]string{"claude-code": "claude"}, []string{root})
	if _, err := s.ValidatePath(alias); err == nil {
		t.Fatalf("%s allowed under %s", alias, root)
	}
}

// A root configured in a case the disk does not store, and a spawn path in a
// third, give the path as stored: the runtime's getcwd and the hint key it
// looks up agree (#1458 review).
func TestAnAllowedPathComesBackAsTheDiskSpellsIt(t *testing.T) {
	base := NormPath(t.TempDir())
	if !caseInsensitive(t, base) {
		t.Skip("volume is case-sensitive")
	}
	if err := os.MkdirAll(filepath.Join(base, "App", "Sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := NewSpawnService(nil, nil, map[proto.AgentType]string{"claude-code": "claude"}, []string{filepath.Join(base, "APP")})
	got, err := s.ValidatePath(filepath.Join(base, "app", "sub"))
	if want := filepath.Join(base, "App", "Sub"); err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	if hintPath(got, "pi") != hintPath(filepath.Join(base, "App", "Sub"), "pi") {
		t.Fatal("the hint key differs from the one the runtime's getcwd gives")
	}
}
