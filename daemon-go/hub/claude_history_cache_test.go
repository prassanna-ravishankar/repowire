package hub

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func claudeLine(t *testing.T, entry map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func userLine(t *testing.T, text string) string {
	return claudeLine(t, map[string]any{"type": "user", "sessionId": "s1", "timestamp": "2026-11-30T10:00:00Z", "message": map[string]any{"role": "user", "content": text}})
}

func assistantLine(t *testing.T, id, text string) string {
	return claudeLine(t, map[string]any{"type": "assistant", "sessionId": "s1", "uuid": id, "timestamp": "2026-11-30T10:00:01Z",
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": "ls"}}, map[string]any{"type": "text", "text": text}}}})
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// TestClaudeHistoryCacheMatchesAFullParse (#666): parsing a transcript in
// appended pieces gives exactly what parsing it whole gives, including an
// assistant turn still open at a boundary and a line caught half-written.
func TestClaudeHistoryCacheMatchesAFullParse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	cache := &claudeHistoryCache{files: map[string]*claudeHistoryFile{}}
	check := func(step string) {
		t.Helper()
		if got, want := cache.turns(path), parseClaudeHistory(path); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s:\n got %+v\nwant %+v", step, got, want)
		}
	}

	appendFile(t, path, userLine(t, "first")+assistantLine(t, "a1", "working"))
	check("first read")
	appendFile(t, path, assistantLine(t, "a1b", "still working")) // the open assistant turn grows
	check("assistant turn continued")
	appendFile(t, path, "not json\n"+userLine(t, "second"))
	check("a bad line and the next user turn")

	half := assistantLine(t, "a2", "done")
	appendFile(t, path, half[:len(half)/2])
	if got := cache.turns(path); len(got) != 3 {
		t.Fatalf("a half-written line was parsed: %d turns", len(got))
	}
	appendFile(t, path, half[len(half)/2:])
	check("the line completed")
	if got := cache.turns(path); got[len(got)-1].Text != "done" {
		t.Fatalf("last turn = %+v", got[len(got)-1])
	}
}

func TestClaudeHistoryCacheRereadsARewrittenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	cache := &claudeHistoryCache{files: map[string]*claudeHistoryFile{}}
	appendFile(t, path, userLine(t, "old one")+userLine(t, "old two"))
	cache.turns(path)
	if err := os.WriteFile(path, []byte(userLine(t, "new")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cache.turns(path); len(got) != 1 || got[0].Text != "new" {
		t.Fatalf("after a rewrite: %+v", got)
	}
}

func TestClaudeHistoryCacheIsBounded(t *testing.T) {
	dir := t.TempDir()
	cache := &claudeHistoryCache{files: map[string]*claudeHistoryFile{}}
	for i := range claudeHistoryFiles + 4 {
		path := filepath.Join(dir, fmt.Sprintf("s%d.jsonl", i))
		appendFile(t, path, userLine(t, "hi"))
		cache.turns(path)
	}
	if len(cache.files) != claudeHistoryFiles {
		t.Fatalf("cache holds %d transcripts, bound %d", len(cache.files), claudeHistoryFiles)
	}
	if _, ok := cache.files[filepath.Join(dir, fmt.Sprintf("s%d.jsonl", claudeHistoryFiles+3))]; !ok {
		t.Fatal("the transcript just read was evicted")
	}
}

// TestClaudeHistoryCacheRereadsAnInPlaceRewrite: a file rewritten in place to
// the same size, or truncated and grown past the parsed offset, is parsed
// from the start rather than resumed from a stale offset.
func TestClaudeHistoryCacheRereadsAnInPlaceRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	cache := &claudeHistoryCache{files: map[string]*claudeHistoryFile{}}
	appendFile(t, path, userLine(t, "old"))
	cache.turns(path)
	if err := os.WriteFile(path, []byte(userLine(t, "new")), 0o600); err != nil { // same length
		t.Fatal(err)
	}
	if got := cache.turns(path); len(got) != 1 || got[0].Text != "new" {
		t.Fatalf("after a same-size rewrite: %+v", got)
	}
	if err := os.WriteFile(path, []byte(userLine(t, "regrown")+userLine(t, "and longer")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := cache.turns(path), parseClaudeHistory(path); !reflect.DeepEqual(got, want) {
		t.Fatalf("after truncate and regrow:\n got %+v\nwant %+v", got, want)
	}
	// A long file rewritten only near the parsed end is caught by the tail.
	var long string
	for i := range 200 {
		long += userLine(t, fmt.Sprintf("line %03d", i))
	}
	if err := os.WriteFile(path, []byte(long), 0o600); err != nil {
		t.Fatal(err)
	}
	cache.turns(path)
	edited := long[:len(long)-40] + strings.Replace(long[len(long)-40:], "199", "xyz", 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := cache.turns(path), parseClaudeHistory(path); !reflect.DeepEqual(got, want) {
		t.Fatalf("after an edit near the end: last %q, want %q", got[len(got)-1].Text, want[len(want)-1].Text)
	}
}

// TestClaudeHistoryCacheBoundsAMissedRewrite: a rewrite the cheap checks
// cannot see (the middle of a file, at the same size) is caught by the
// changed modification time; and any parse is redone once it is
// claudeHistoryReparse old.
func TestClaudeHistoryCacheBoundsAMissedRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	cache := &claudeHistoryCache{files: map[string]*claudeHistoryFile{}}
	var long string
	for i := range 200 {
		long += userLine(t, fmt.Sprintf("line %03d", i))
	}
	appendFile(t, path, long)
	cache.turns(path)
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(path, past, past)
	cache.turns(path) // records the old mtime

	if err := os.WriteFile(path, []byte(strings.Replace(long, "line 100", "line xyz", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := cache.turns(path), parseClaudeHistory(path); !reflect.DeepEqual(got, want) {
		t.Fatal("a same-size middle rewrite was not parsed again")
	}

	// A growing middle rewrite: only the age bound catches it.
	appendFile(t, path, "")
	cache.mu.Lock()
	cache.files[path].parsed = time.Now().Add(-claudeHistoryReparse)
	cache.mu.Unlock()
	grown := strings.Replace(long, "line 050", "line abc", 1) + userLine(t, "more")
	if err := os.WriteFile(path, []byte(grown), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := cache.turns(path), parseClaudeHistory(path); !reflect.DeepEqual(got, want) {
		t.Fatal("a parse older than claudeHistoryReparse was resumed")
	}
}
