package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// orchestratorUserFiles are the shipped files init seeds and the user then
// owns: update never writes them.
var orchestratorUserFiles = []string{"BOOTSTRAP.md", "SOUL.md", "comms.md", "projects.md", "memory/MEMORY.md"}

// Every shipped file is a template or the user's, so a new asset has to be
// placed in one of the two before it ships.
func TestEveryOrchestratorAssetIsATemplateOrTheUsers(t *testing.T) {
	templates := orchestratorTemplates()
	_ = fs.WalkDir(orchestratorAssets, orchestratorAssetRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(path, orchestratorAssetRoot+"/")
		isTemplate, isUsers := slices.Contains(templates, rel), slices.Contains(orchestratorUserFiles, rel)
		if isTemplate == isUsers {
			t.Errorf("%s: template=%v user=%v; it must be exactly one", rel, isTemplate, isUsers)
		}
		return nil
	})
	if !slices.Contains(templates, "AGENTS.md") || !slices.Contains(templates, ".agents/skills/delegation/SKILL.md") {
		t.Fatalf("templates = %v", templates)
	}
}

// update rewrites drifted templates, keeping the user's copy as .bak, adds
// missing ones, and leaves the user's files and own skills alone.
func TestOrchestratorUpdateRewritesOnlyTemplates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := initOrchestrator(false); err != nil {
		t.Fatal(err)
	}
	workspace := home(".repowire", "orchestrator")
	write := func(rel, text string) {
		t.Helper()
		path := filepath.Join(workspace, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(rel string) string {
		raw, _ := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(rel)))
		return string(raw)
	}
	write("AGENTS.md", "my edited agents file")
	write("comms.md", "my comms")
	write("memory/MEMORY.md", "my memory")
	write(".agents/skills/mine/SKILL.md", "my own skill")
	_ = os.Remove(filepath.Join(workspace, ".agents", "skills", "handover", "SKILL.md"))

	if hint := orchestratorDriftHint(); !strings.Contains(hint, "2 template file(s)") {
		t.Fatalf("hint before update = %q", hint)
	}
	stdout := captureStdout(t, func() {
		if code := updateOrchestrator(); code != 0 {
			t.Fatal("update failed")
		}
	})
	if !strings.Contains(stdout, "AGENTS.md: updated (yours kept as AGENTS.md.bak.") || !strings.Contains(stdout, ".agents/skills/handover/SKILL.md: added") {
		t.Fatalf("stdout = %q", stdout)
	}
	shipped, _ := orchestratorAssets.ReadFile(orchestratorAssetRoot + "/AGENTS.md")
	if read("AGENTS.md") != string(shipped) {
		t.Fatal("AGENTS.md is not the shipped template")
	}
	backups, _ := filepath.Glob(filepath.Join(workspace, "AGENTS.md.bak.*"))
	if len(backups) != 1 {
		t.Fatalf("backups = %v", backups)
	}
	if raw, _ := os.ReadFile(backups[0]); string(raw) != "my edited agents file" {
		t.Fatalf("backup holds %q", raw)
	}
	for rel, want := range map[string]string{"comms.md": "my comms", "memory/MEMORY.md": "my memory", ".agents/skills/mine/SKILL.md": "my own skill"} {
		if got := read(rel); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if target, err := os.Readlink(filepath.Join(workspace, ".claude", "skills", "handover")); err != nil || target != filepath.Join("..", "..", ".agents", "skills", "handover") {
		t.Fatalf("handover link = %q, %v", target, err)
	}
	if hint := orchestratorDriftHint(); hint != "" {
		t.Fatalf("hint after update = %q", hint)
	}
	stdout = captureStdout(t, func() { updateOrchestrator() })
	if !strings.Contains(stdout, "up to date") {
		t.Fatalf("second update = %q", stdout)
	}
}
