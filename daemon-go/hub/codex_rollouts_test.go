package hub

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func writeRollout(t *testing.T, path, session, cwd string, extra ...string) {
	t.Helper()
	body := `{"type":"session_meta","payload":{"id":"` + session + `","cwd":"` + cwd + `"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":"mentions \"session_meta\" in text"}}` + "\n"
	for _, line := range extra {
		body += line + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestCodexRolloutSelection (#666): rollouts are selected by working
// directory and session from metadata read once per file version; a changed
// file is read again, and a removed one leaves the cache.
func TestCodexRolloutSelection(t *testing.T) {
	dir := t.TempDir()
	app, other := filepath.Join(dir, "app"), filepath.Join(dir, "other")
	a := filepath.Join(dir, "rollout-a.jsonl")
	b := filepath.Join(dir, "rollout-b.jsonl")
	c := filepath.Join(dir, "rollout-c.jsonl")
	writeRollout(t, a, "s-a", app)
	writeRollout(t, b, "s-b", app)
	writeRollout(t, c, "s-c", other, `{"type":"turn_context","payload":{"cwd":"`+app+`"}}`)
	cache := &codexRolloutCache{files: map[string]codexRollout{}}
	paths := []string{a, b, c}

	if got := cache.matching(paths, app, ""); !slices.Equal(got, []string{a, b, c}) {
		t.Fatalf("by cwd (including a later turn_context): %v", got)
	}
	if got := cache.matching(paths, app, "s-b"); !slices.Equal(got, []string{b}) {
		t.Fatalf("by session: %v", got)
	}
	if got := cache.matching(paths, other, ""); !slices.Equal(got, []string{c}) {
		t.Fatalf("other cwd: %v", got)
	}

	// A rewritten file is read again (its size changes).
	writeRollout(t, a, "s-a", other, `{"type":"turn_context","payload":{"cwd":"`+other+`"}}`)
	future := time.Now().Add(time.Minute)
	_ = os.Chtimes(a, future, future)
	if got := cache.matching(paths, app, ""); !slices.Equal(got, []string{b, c}) {
		t.Fatalf("after a's cwd changed: %v", got)
	}

	// A removed rollout leaves the cache.
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	cache.matching([]string{a, c}, app, "")
	if _, held := cache.files[b]; held || len(cache.files) != 2 {
		t.Fatalf("cache after removal holds %d files (b held: %v)", len(cache.files), held)
	}
}
