package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A live agent's session changes (GET /peers/changes): the lines its edit
// tools added and removed in its current session, its subagents' and
// threads' included, and how many files they touched. Counted from the
// same edit diffs the tool-call detail reads, never from git: per agent,
// where git can't tell two agents in one worktree apart. So an edit later
// undone counts both ways, and a change made through a shell command
// (sed, git checkout, a formatter) doesn't count.
type sessionChanges struct {
	SessionID string `json:"session_id"`
	Added     int    `json:"added"`
	Removed   int    `json:"removed"`
	Files     int    `json:"files"`
}

// editTally is one transcript's edits so far. Reading on from offset, a
// request reads only what the agent wrote since the last one.
type editTally struct {
	info           os.FileInfo
	offset         int64
	print          []byte // what was read, as parsedPrint marks it
	added, removed int
	files          map[string]bool
	pending        map[string]claudeUse // Claude: an edit's tool_use, until its result
	threads        []string             // Codex: the subagent threads it started
	acpCounted     map[string]bool      // ACP: the edits already counted
}

type claudeUse struct {
	name  string
	input map[string]any
}

type editTallies struct {
	mu    sync.Mutex
	files map[string]*editTally
}

var sessionEdits = &editTallies{files: map[string]*editTally{}}

// read returns path's tally, read on to its end; ok is false when there is
// no such file. A file that was replaced, shrank, or was rewritten under
// what was read (its parsedPrint changed, as the history cache checks) is
// read again from the start. The tally returned is a copy.
//
// One lock for every transcript: the first request after a daemon restart
// reads each live session whole under it, and others wait. Fine at the rate
// the Agents list asks; per-file locks if that changes.
func (c *editTallies) read(path, backend string) (editTally, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return editTally{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.files[path]
	if t == nil || !os.SameFile(t.info, info) || info.Size() < t.offset || !bytes.Equal(parsedPrint(path, t.offset), t.print) {
		t = &editTally{files: map[string]bool{}, pending: map[string]claudeUse{}}
		c.files[path] = t
	}
	t.info = info
	if info.Size() > t.offset {
		t.offset += t.feed(path, t.offset, backend)
		t.print = parsedPrint(path, t.offset)
	}
	out := *t
	out.files = maps.Clone(t.files)
	out.threads = append([]string(nil), t.threads...)
	return out, true
}

// keep forgets the tallies of transcripts no live agent's session reads.
func (c *editTallies) keep(paths map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for path := range c.files {
		if !paths[path] {
			delete(c.files, path)
		}
	}
}

// feed counts the whole lines from offset, and returns the bytes it read: a
// line still being written waits for the next request.
func (t *editTally) feed(path string, offset int64, backend string) int64 {
	file, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return 0
	}
	reader := bufio.NewReaderSize(file, 64*1024)
	var read int64
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return read
		}
		read += int64(len(line))
		switch backend {
		case "claude-code":
			t.claudeLine(line)
		case acpHistoryBackend:
			t.acpLine(line)
		default:
			t.codexLine(line)
		}
	}
}

// claudeLine counts an edit once its result is recorded, through claudeEdit
// as its detail reads it; a failed edit changed nothing.
func (t *editTally) claudeLine(line []byte) {
	if !bytes.Contains(line, []byte(`"tool_use"`)) && !bytes.Contains(line, []byte(`"tool_result"`)) {
		return
	}
	var entry map[string]any
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	message, _ := entry["message"].(map[string]any)
	for _, raw := range asSlice(message["content"]) {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "tool_use":
			name, _ := item["name"].(string)
			id, _ := item["id"].(string)
			switch name {
			case "Edit", "MultiEdit", "Write", "NotebookEdit":
				input, _ := item["input"].(map[string]any)
				t.pending[id] = claudeUse{name: name, input: input}
			}
		case "tool_result":
			id, _ := item["tool_use_id"].(string)
			use, ok := t.pending[id]
			if !ok {
				continue
			}
			delete(t.pending, id)
			if failed, _ := item["is_error"].(bool); failed {
				continue
			}
			structured, _ := entry["toolUseResult"].(map[string]any)
			t.count(claudeEdit(use.name, use.input, structured, math.MaxInt))
		}
	}
}

// codexLine counts a completed patch through codexEdit, and notes the
// subagent threads the rollout starts.
func (t *editTally) codexLine(line []byte) {
	if !bytes.Contains(line, []byte(`"item_completed"`)) {
		return
	}
	var entry map[string]any
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	payload, _ := entry["payload"].(map[string]any)
	item, _ := payload["item"].(map[string]any)
	if payload["type"] != "item_completed" {
		return
	}
	switch item["type"] {
	case "FileChange":
		if call, ok := codexItemCall(payload); ok && call.Status != toolFailed {
			t.count(codexEdit(item, math.MaxInt))
		}
	case "SubAgentActivity":
		if thread := stringField(item, "agent_thread_id"); item["kind"] == "started" && thread != "" {
			t.threads = append(t.threads, thread)
		}
	}
}

// threadRollouts remembers where each Codex thread's rollout is: it never
// moves, so it is globbed for once, not on every request. One not found yet
// is looked for again.
type threadRolloutCache struct {
	mu    sync.Mutex
	paths map[string]string
}

var threadRollouts = &threadRolloutCache{paths: map[string]string{}}

func (c *threadRolloutCache) of(thread string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if path, ok := c.paths[thread]; ok {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	path := codexRolloutFor(thread)
	if path != "" {
		c.paths[thread] = path
	}
	return path
}

func (t *editTally) count(edit *toolEditDetail) {
	for _, file := range edit.Files {
		if file.Path != "" {
			t.files[file.Path] = true
		}
		for _, hunk := range file.Hunks {
			for _, line := range hunk.Lines {
				switch {
				case strings.HasPrefix(line, "+"):
					t.added++
				case strings.HasPrefix(line, "-"):
					t.removed++
				}
			}
		}
	}
}

// sessionChangesOf sums peer's session transcripts, its Claude subagents'
// and its Codex threads' (to the depth the timeline nests them), into read.
// ok is false for a runtime without local history or a session not known yet.
func (h *Hub) sessionChangesOf(ctx context.Context, peer *proto.Peer, read map[string]bool) (sessionChanges, bool) {
	backend := string(peer.Backend)
	if !localHistory(backend) {
		return sessionChanges{}, false
	}
	paths, session := historyPaths(peer, h.peerBinding(ctx, peer, ""), "")
	if session == "" && len(paths) == 0 {
		return sessionChanges{}, false
	}
	out := sessionChanges{SessionID: session}
	files := map[string]bool{}
	var add func(path string, depth int)
	add = func(path string, depth int) {
		absolute, _ := filepath.Abs(path)
		if read[absolute] {
			return
		}
		read[absolute] = true
		tally, ok := sessionEdits.read(absolute, backend)
		if !ok {
			return
		}
		out.Added += tally.added
		out.Removed += tally.removed
		maps.Copy(files, tally.files)
		if depth >= subagentDepth {
			return
		}
		for _, thread := range tally.threads {
			if rollout := threadRollouts.of(thread); rollout != "" {
				add(rollout, depth+1)
			}
		}
	}
	for _, path := range paths {
		add(path, 0)
		if backend == "claude-code" {
			found, _ := filepath.Glob(filepath.Join(claudeSubagentDirFor(path), "agent-*.jsonl"))
			for _, subagent := range found {
				add(subagent, 1)
			}
		}
	}
	out.Files = len(files)
	return out, true
}

// handleSessionChanges answers every live agent's session changes by peer
// id. Computed on request, never polled.
func (h *Hub) handleSessionChanges(w http.ResponseWriter, r *http.Request) {
	changes := map[string]sessionChanges{}
	read := map[string]bool{}
	for _, peer := range h.reg.GetAllPeers() {
		if peer.Status == proto.StatusOffline {
			continue
		}
		if c, ok := h.sessionChangesOf(r.Context(), peer, read); ok {
			changes[string(peer.PeerID)] = c
		}
	}
	sessionEdits.keep(read)
	writeJSON(w, http.StatusOK, map[string]any{"changes": changes})
}
