package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

type historyTurn struct {
	Role       string      `json:"role"`
	Text       string      `json:"text"`
	Timestamp  string      `json:"timestamp"`
	SessionID  string      `json:"session_id"`
	TurnID     string      `json:"turn_id"`
	ToolCalls  []toolCall  `json:"tool_calls"`
	Provenance *Provenance `json:"provenance,omitempty"` // user turns only
	LineOffset int         `json:"-"`
	runtime    turnRuntime // how the runtime recorded a user turn
	source     string      // the transcript it was read from
	backend    string
}
type historyResult struct {
	Turns                    []historyTurn
	Status, Backend, Message string
}

func (h *Hub) registerHistoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /peers/{name}/timeline", h.requireAuth(h.handlePeerTimeline))
	mux.HandleFunc("GET /peers/{name}/timeline/search", h.requireAuth(h.handleSearchPeerTimeline))
	mux.HandleFunc("GET /peers/{name}/transcript", h.requireAuth(h.handlePeerTranscript))
	mux.HandleFunc("GET /peers/{name}/tool-calls/{call_id}", h.requireAuth(h.handlePeerToolCall))
	// The literal path wins over /peers/{name}, so a peer named "changes"
	// stays reachable by id and this route still answers.
	mux.HandleFunc("GET /peers/changes", h.requireAuth(h.handleSessionChanges))
}

func (h *Hub) historyPeer(w http.ResponseWriter, r *http.Request) (*proto.Peer, *state.SessionBinding, bool) {
	var circle *string
	if value := r.URL.Query().Get("circle"); value != "" {
		circle = &value
	}
	peer, err := h.reg.GetPeerByName(r.PathValue("name"), circle)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return nil, nil, false
	}
	if peer == nil {
		writeJSONError(w, http.StatusNotFound, "Peer not found: "+r.PathValue("name"))
		return nil, nil, false
	}
	sessionID := r.URL.Query().Get("session_id")
	binding := h.peerBinding(r.Context(), peer, sessionID)
	if sessionID != "" && !sessionIsPeers(peer, binding, sessionID) {
		// A session id names a transcript file, so only this peer's own
		// sessions are read: another agent working in the same folder is
		// not this one's history.
		writeJSONError(w, http.StatusNotFound, "session "+sessionID+" is not "+string(peer.DisplayName)+"'s")
		return nil, nil, false
	}
	return peer, binding, true
}

// sessionIsPeers reports whether sessionID is one of peer's runtime
// sessions: the one it reports as its own, or one a session binding records
// for it.
func sessionIsPeers(peer *proto.Peer, binding *state.SessionBinding, sessionID string) bool {
	if own := runtimeSessionIDFromMetadata(peer.Metadata); own != nil && *own == sessionID {
		return true
	}
	if binding == nil || binding.RuntimeSessionID == nil || *binding.RuntimeSessionID != sessionID {
		return false
	}
	id := string(peer.PeerID)
	return binding.PeerID != nil && *binding.PeerID == id || binding.CurrentExecutorPeerID != nil && *binding.CurrentExecutorPeerID == id
}

// peerBinding is the session binding whose history is peer's: the one for
// sessionID when given, else peer's only binding at its backend and path, or
// the one its runtime reported as its own.
func (h *Hub) peerBinding(ctx context.Context, peer *proto.Peer, sessionID string) *state.SessionBinding {
	var binding *state.SessionBinding
	if h.store != nil {
		if sessionID != "" {
			backend, path := string(peer.Backend), peer.Path
			binding, _ = h.store.GetByRuntimeSession(ctx, sessionID, &backend, &path)
			if binding == nil {
				binding, _ = h.store.GetByRuntimeSession(ctx, sessionID, &backend, nil)
			}
		} else {
			bindings, _ := h.store.ListBindingsByPeer(ctx, string(peer.PeerID))
			usable := []*state.SessionBinding{}
			for _, item := range bindings {
				if item.Backend == string(peer.Backend) && item.ProjectPath == peer.Path {
					usable = append(usable, item)
				}
			}
			if len(usable) == 1 {
				binding = usable[0]
			} else if own := runtimeSessionIDFromMetadata(peer.Metadata); own != nil {
				for _, item := range usable {
					if item.RuntimeSessionID != nil && *item.RuntimeSessionID == *own {
						binding = item
						break
					}
				}
			}
		}
	}
	return binding
}

// historyPaths are the transcripts of peer's session, and the session: the
// one given, else its binding's, else the one its runtime reported. Both
// empty while the session is not known yet.
func historyPaths(peer *proto.Peer, binding *state.SessionBinding, sessionID string) ([]string, string) {
	backend := string(peer.Backend)
	paths := []string{}
	if binding != nil {
		if binding.RuntimeSourceURI != nil {
			if path := historySourcePath(*binding.RuntimeSourceURI, backend); path != "" {
				paths = append(paths, path)
			}
		}
		if sessionID == "" && binding.RuntimeSessionID != nil {
			sessionID = *binding.RuntimeSessionID
		}
	}
	if sessionID == "" {
		// The peer's own runtime session, as its hook or bridge reported it.
		if own := runtimeSessionIDFromMetadata(peer.Metadata); own != nil {
			sessionID = *own
		}
	}
	if sessionID != "" {
		if backend == acpHistoryBackend {
			// The plug writes each session's transcript under one name.
			paths = append(paths, filepath.Join(service.ACPTranscriptDir(), service.ACPTranscriptName(sessionID)))
		} else if backend == "claude-code" {
			// Claude Code writes a session only to <session id>.jsonl, so a
			// known session reads that one file (#666).
			for _, dir := range service.ClaudeProjectDirs(peer.Path) {
				paths = append(paths, filepath.Join(dir, sessionID+".jsonl"))
			}
		} else {
			home, _ := os.UserHomeDir()
			found, _ := filepath.Glob(filepath.Join(home, ".codex", "sessions", "*", "*", "*", "rollout-*.jsonl"))
			paths = append(paths, codexRollouts.matching(found, peer.Path, sessionID)...)
		}
	}
	return paths, sessionID
}

// localHistory reports whether backend has a history the daemon can read:
// Claude Code's and Codex's own transcripts, and the ACP plug's.
func localHistory(backend string) bool {
	return backend == "claude-code" || backend == "codex" || backend == acpHistoryBackend
}

func loadHistory(peer *proto.Peer, binding *state.SessionBinding, sessionID string) historyResult {
	backend := string(peer.Backend)
	historyBackend := backend
	if !localHistory(backend) {
		return historyResult{Turns: []historyTurn{}, Status: "unsupported", Backend: historyBackend, Message: service.RuntimeName(historyBackend) + " local history is not supported."}
	}
	paths, sessionID := historyPaths(peer, binding, sessionID)
	if sessionID == "" && len(paths) == 0 {
		// A peer is its own runtime session, never its path: another session
		// working in the same directory must not show up in this one's
		// transcript (#721). Until the session is known, say so.
		return historyResult{Turns: []historyTurn{}, Status: "unavailable", Backend: historyBackend,
			Message: "This peer's " + historyBackend + " session is not known yet; it is recorded on the session's first turn."}
	}
	seen := map[string]bool{}
	turns := []historyTurn{}
	for _, path := range paths {
		absolute, _ := filepath.Abs(path)
		if seen[absolute] {
			continue
		}
		seen[absolute] = true
		switch backend {
		case "claude-code":
			turns = append(turns, claudeHistories.turns(path)...)
		case acpHistoryBackend:
			turns = append(turns, readACPHistory(path)...)
		default:
			turns = append(turns, parseCodexHistory(path)...)
		}
	}
	if sessionID != "" {
		filtered := turns[:0]
		for _, turn := range turns {
			if turn.SessionID == sessionID {
				filtered = append(filtered, turn)
			}
		}
		turns = filtered
	}
	sort.Slice(turns, func(i, j int) bool { return historyKey(turns[i]) > historyKey(turns[j]) })
	status, message := "unavailable", "No "+historyBackend+" history found for this peer path."
	if len(turns) > 0 {
		status, message = "available", historyBackend+" history loaded."
	}
	return historyResult{Turns: turns, Status: status, Backend: historyBackend, Message: message}
}

func historySourcePath(raw, backend string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	home, _ := os.UserHomeDir()
	path, _ := url.PathUnescape(parsed.Path)
	switch parsed.Scheme {
	case "claude-jsonl":
		return filepath.Join(home, ".claude", "projects", strings.TrimPrefix(path, "/"))
	case "codex-rollout":
		return filepath.Join(home, ".codex", "sessions", strings.TrimPrefix(path, "/"))
	case service.ACPSourceScheme:
		// A file name in the plug's directory, never a path out of it.
		return filepath.Join(service.ACPTranscriptDir(), filepath.Base(path))
	case "file":
		return expandHome(path, home)
	case "":
		return expandHome(raw, home)
	}
	// Compatibility with backend-specific locator schemes whose path payload is
	// still relative to the runtime's standard history root.
	if backend == "claude-code" && strings.HasPrefix(parsed.Scheme, "claude") {
		return filepath.Join(home, ".claude", "projects", strings.TrimPrefix(path, "/"))
	}
	if backend == "codex" && strings.HasPrefix(parsed.Scheme, "codex") {
		return filepath.Join(home, ".codex", "sessions", strings.TrimPrefix(path, "/"))
	}
	return ""
}

func expandHome(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, strings.TrimPrefix(path, "~/"))
	}
	return path
}

// codexRollout is what selecting a Codex rollout needs from it: the working
// directories and session ids it records. Reading them means scanning the
// whole file, so they are kept per file and read again only when the file's
// size or modification time changes (#666).
type codexRollout struct {
	size     int64
	modified time.Time
	cwds     []string
	sessions []string
}

type codexRolloutCache struct {
	mu    sync.Mutex
	files map[string]codexRollout
}

var codexRollouts = &codexRolloutCache{files: map[string]codexRollout{}}

// matching returns the rollouts recorded in cwd (and, when sessionID is set,
// for that session). The cache is rebuilt from paths on each call, so it
// never holds more than the rollouts that exist.
func (c *codexRolloutCache) matching(paths []string, cwd, sessionID string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := make(map[string]codexRollout, len(paths))
	var out []string
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		meta, ok := c.files[path]
		if !ok || meta.size != info.Size() || !meta.modified.Equal(info.ModTime()) {
			meta = readCodexRollout(path)
			meta.size, meta.modified = info.Size(), info.ModTime()
		}
		next[path] = meta
		if !slices.ContainsFunc(meta.cwds, func(dir string) bool { return samePath(dir, cwd) }) {
			continue
		}
		if sessionID != "" && len(meta.sessions) > 0 && !slices.Contains(meta.sessions, sessionID) {
			continue
		}
		out = append(out, path)
	}
	c.files = next
	return out
}

// readCodexRollout scans a rollout for its session_meta and turn_context
// lines, decoding only those.
func readCodexRollout(path string) codexRollout {
	var meta codexRollout
	file, err := os.Open(path)
	if err != nil {
		return meta
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte(`"session_meta"`)) && !bytes.Contains(line, []byte(`"turn_context"`)) {
			continue
		}
		var entry struct {
			Type    string `json:"type"`
			Payload struct {
				CWD string `json:"cwd"`
				ID  string `json:"id"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &entry) != nil || (entry.Type != "session_meta" && entry.Type != "turn_context") {
			continue
		}
		if entry.Payload.CWD != "" && !slices.Contains(meta.cwds, entry.Payload.CWD) {
			meta.cwds = append(meta.cwds, entry.Payload.CWD)
		}
		if entry.Type == "session_meta" && entry.Payload.ID != "" && !slices.Contains(meta.sessions, entry.Payload.ID) {
			meta.sessions = append(meta.sessions, entry.Payload.ID)
		}
	}
	return meta
}
func samePath(left, right string) bool {
	a, e1 := filepath.Abs(left)
	b, e2 := filepath.Abs(right)
	return e1 == nil && e2 == nil && filepath.Clean(a) == filepath.Clean(b)
}
func readJSONLines(path string) []map[string]any {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var out []map[string]any
	for scanner.Scan() {
		var item map[string]any
		if json.Unmarshal(scanner.Bytes(), &item) == nil {
			out = append(out, item)
		}
	}
	return out
}
func contentText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if item, ok := value.(map[string]any); ok {
		text, _ := item["text"].(string)
		return text
	}
	values, _ := value.([]any)
	parts := []string{}
	for _, raw := range values {
		if text, ok := raw.(string); ok {
			parts = append(parts, text)
			continue
		}
		item, _ := raw.(map[string]any)
		typ, _ := item["type"].(string)
		if typ == "text" || typ == "input_text" || typ == "output_text" {
			if text, _ := item["text"].(string); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
func toolSummary(value any) string {
	raw, _ := json.Marshal(value)
	text := string(raw)
	if len(text) > 300 {
		text = text[:297] + "..."
	}
	return text
}

// claudeHistoryFiles bounds claudeHistoryCache: the transcripts read most
// recently stay parsed; the rest are parsed again when next asked for.
// Subagent transcripts share it with the sessions that started them.
const claudeHistoryFiles = 64

// claudeHistoryCache parses each Claude Code transcript once and then only
// what was appended (#666): a long session's file reaches tens of MB, and
// every transcript or timeline request used to parse all of it.
//
// Transcripts are append-only. A file rewritten anyway is parsed again from
// the start when it was replaced, shrank, changed at the same size, or no
// longer matches the parsed bytes' start and end (parsedPrint). A rewrite that
// grows the file and changes only its middle is not detected that way, so a
// parse is also redone once it is claudeHistoryReparse old: any rewrite shows
// within that time.
const claudeHistoryReparse = 10 * time.Minute

type claudeHistoryCache struct {
	mu    sync.Mutex
	files map[string]*claudeHistoryFile
}

type claudeHistoryFile struct {
	info   os.FileInfo
	offset int64 // bytes parsed: always the end of a complete line
	print  []byte
	parser *claudeHistoryParser
	parsed time.Time // when the parse started from byte 0
	used   time.Time
}

// parsedPrint is the start of the parsed bytes and their last stretch before
// offset: a file rewritten in place (same size, or truncated and grown again)
// no longer matches it, so it is parsed from the start instead of resumed.
func parsedPrint(path string, offset int64) []byte {
	const head, tail = 4096, 256
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	n := min(offset, head)
	buf := make([]byte, n, n+tail)
	if _, err := io.ReadFull(file, buf); err != nil {
		return nil
	}
	if offset > head {
		end := make([]byte, min(offset-head, tail))
		if _, err := file.ReadAt(end, offset-int64(len(end))); err != nil {
			return nil
		}
		buf = append(buf, end...)
	}
	return buf
}

var claudeHistories = &claudeHistoryCache{files: map[string]*claudeHistoryFile{}}

// turns returns path's turns, parsing only the bytes appended since the last
// call. A file that shrank or was replaced is parsed from the start.
func (c *claudeHistoryCache) turns(path string) []historyTurn {
	info, err := os.Stat(path)
	if err != nil {
		return []historyTurn{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	f := c.files[path]
	if f == nil || !os.SameFile(f.info, info) || info.Size() < f.offset ||
		(info.Size() == f.info.Size() && !info.ModTime().Equal(f.info.ModTime())) ||
		now.Sub(f.parsed) >= claudeHistoryReparse ||
		!bytes.Equal(parsedPrint(path, f.offset), f.print) {
		f = &claudeHistoryFile{parser: newClaudeHistoryParser(path), parsed: now}
		c.files[path] = f
		c.evict(path)
	}
	f.info, f.used = info, now
	if info.Size() > f.offset {
		f.offset += feedClaudeLines(path, f.offset, f.parser)
		f.print = parsedPrint(path, f.offset)
	}
	return f.parser.turns()
}

// evict drops the least recently used transcripts beyond the bound, never
// keep (the one being read).
func (c *claudeHistoryCache) evict(keep string) {
	for len(c.files) > claudeHistoryFiles {
		oldest := ""
		for path, f := range c.files {
			if path != keep && (oldest == "" || f.used.Before(c.files[oldest].used)) {
				oldest = path
			}
		}
		delete(c.files, oldest)
	}
}

// feedClaudeLines feeds the complete lines of path from offset on to p and
// returns how many bytes they span. A last line without its newline is still
// being written, so it is left for the next read.
func feedClaudeLines(path string, offset int64, p *claudeHistoryParser) int64 {
	file, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return 0
	}
	reader := bufio.NewReaderSize(file, 64*1024)
	var consumed int64
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return consumed // EOF: a partial line (or nothing) is left unread
		}
		consumed += int64(len(line))
		var entry map[string]any
		if json.Unmarshal(line, &entry) == nil {
			p.feed(entry)
		}
	}
}

// parseClaudeHistory parses a whole Claude Code transcript.
func parseClaudeHistory(path string) []historyTurn {
	p := newClaudeHistoryParser(path)
	for _, entry := range readJSONLines(path) {
		p.feed(entry)
	}
	return p.turns()
}

// claudeHistoryParser turns transcript entries into history turns, one entry
// at a time, so an append-only transcript can be parsed incrementally
// (claudeHistoryCache). An assistant turn stays pending until the next user
// turn; turns() includes it. A tool call is running until its tool_result
// arrives, which may be after its turn is done.
type claudeHistoryParser struct {
	sessionFallback string
	source          string
	sidechain       bool // a subagent's transcript: every entry is a sidechain
	offset          int  // decoded entries fed so far
	done            []historyTurn
	assistant       *historyTurn
	calls           map[string]callRef
}

// callRef locates a tool call: turn indexes done, or is len(done) for the
// pending assistant turn, which is the next one done.
type callRef struct{ turn, call int }

func newClaudeHistoryParser(path string) *claudeHistoryParser {
	return &claudeHistoryParser{sessionFallback: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), source: path,
		sidechain: filepath.Base(filepath.Dir(path)) == "subagents", done: []historyTurn{}, calls: map[string]callRef{}}
}

func (p *claudeHistoryParser) flush() {
	if p.assistant != nil {
		// A call still without its result keeps no input past its turn: a
		// big Write's content must not live on in the cache.
		for i := range p.assistant.ToolCalls {
			p.assistant.ToolCalls[i].input = nil
		}
	}
	if p.assistant != nil && (p.assistant.Text != "" || len(p.assistant.ToolCalls) > 0) {
		p.done = append(p.done, *p.assistant)
	}
	p.assistant = nil
}

func (p *claudeHistoryParser) call(id string) *toolCall {
	ref, ok := p.calls[id]
	if !ok {
		return nil
	}
	if ref.turn < len(p.done) {
		return &p.done[ref.turn].ToolCalls[ref.call]
	}
	if p.assistant != nil && ref.call < len(p.assistant.ToolCalls) {
		return &p.assistant.ToolCalls[ref.call]
	}
	return nil
}

// turns returns the parsed turns so far; the slice and their tool calls are
// the caller's, since a later tool_result updates the parser's own.
func (p *claudeHistoryParser) turns() []historyTurn {
	out := make([]historyTurn, len(p.done), len(p.done)+1)
	copy(out, p.done)
	if p.assistant != nil && (p.assistant.Text != "" || len(p.assistant.ToolCalls) > 0) {
		out = append(out, *p.assistant)
	}
	for i := range out {
		out[i].ToolCalls = cloneCalls(out[i].ToolCalls)
	}
	return out
}

func (p *claudeHistoryParser) feed(entry map[string]any) {
	offset := p.offset
	p.offset++
	typ, _ := entry["type"].(string)
	if typ != "user" && typ != "assistant" {
		return
	}
	if sidechain, _ := entry["isSidechain"].(bool); sidechain && !p.sidechain {
		return // a subagent's entry written inline: read from its own transcript
	}
	message, _ := entry["message"].(map[string]any)
	content := message["content"]
	timestamp, _ := entry["timestamp"].(string)
	if typ == "user" {
		if values, ok := content.([]any); ok && len(values) > 0 {
			allTools := true
			for _, raw := range values {
				item, _ := raw.(map[string]any)
				if item["type"] != "tool_result" {
					allTools = false
					continue
				}
				id, _ := item["tool_use_id"].(string)
				if call := p.call(id); call != nil {
					claudeToolResult(call, item, entry)
				}
			}
			if allTools {
				return
			}
		}
		p.flush()
		raw := contentText(content)
		text := proto.StripRecall(raw)
		if text == "" {
			return
		}
		session, _ := entry["sessionId"].(string)
		if session == "" {
			session = p.sessionFallback
		}
		origin, _ := entry["origin"].(map[string]any)
		originKind, _ := origin["kind"].(string)
		isMeta, _ := entry["isMeta"].(bool)
		compact, _ := entry["isCompactSummary"].(bool)
		p.done = append(p.done, historyTurn{Role: "user", Text: text, Timestamp: timestamp, SessionID: session, TurnID: fmt.Sprintf("history:%s:%d", session, offset), ToolCalls: []toolCall{}, LineOffset: offset,
			runtime: turnRuntime{backend: "claude-code", raw: raw, originKind: originKind, isMeta: isMeta, compact: compact}, source: p.source, backend: "claude-code"})
		return
	}
	session, _ := entry["sessionId"].(string)
	if session == "" {
		session = p.sessionFallback
	}
	if p.assistant == nil {
		id, _ := entry["uuid"].(string)
		if id == "" {
			id, _ = entry["id"].(string)
		}
		if id == "" {
			id, _ = message["id"].(string)
		}
		if id == "" {
			id = fmt.Sprintf("history:%s:%d", session, offset)
		}
		p.assistant = &historyTurn{Role: "assistant", SessionID: session, TurnID: id, ToolCalls: []toolCall{}, Timestamp: timestamp, LineOffset: offset, source: p.source, backend: "claude-code"}
	}
	if values, ok := content.([]any); ok {
		for _, raw := range values {
			item, _ := raw.(map[string]any)
			if item["type"] == "tool_use" {
				name, _ := item["name"].(string)
				if name == "" {
					name = "unknown"
				}
				id, _ := item["id"].(string)
				call := claudeCall(name)
				call.ID, call.Input, call.Status, call.StartedAt = id, toolSummary(item["input"]), toolRunning, timestamp
				switch name {
				case "Edit", "MultiEdit", "Write", "NotebookEdit", "Bash":
					// Kept whole until its result: the done card reads it then.
					call.input, _ = item["input"].(map[string]any)
				}
				p.assistant.ToolCalls = append(p.assistant.ToolCalls, call)
				if id != "" {
					p.calls[id] = callRef{turn: len(p.done), call: len(p.assistant.ToolCalls) - 1}
				}
			}
		}
	}
	if text := contentText(content); text != "" {
		p.assistant.Text = text
		p.assistant.Timestamp = timestamp
		p.assistant.LineOffset = offset
	}
}

func parseCodexHistory(path string) []historyTurn {
	return readCodexHistory(path).turns
}

// codexHistory is a rollout's turns, and the subagent role and task (its
// agent path's name, else its nickname) its session_meta records when the
// rollout is a subagent's.
type codexHistory struct {
	turns      []historyTurn
	role, task string
}

// readCodexHistory reads a rollout into one user turn per user message and
// one assistant turn per Codex turn: its tool calls, and its final answer
// (its latest commentary until there is one). Tool calls come from the
// item_completed events, which carry status and times; a model-level call
// still waiting for its output shows as running. Rollouts without those
// events fall back to the model-level calls alone.
func readCodexHistory(path string) codexHistory {
	entries := readJSONLines(path)
	out := codexHistory{turns: []historyTurn{}}
	session := strings.TrimPrefix(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), "rollout-")
	items := slices.ContainsFunc(entries, func(entry map[string]any) bool {
		payload, _ := entry["payload"].(map[string]any)
		return entry["type"] == "event_msg" && payload["type"] == "item_completed"
	})
	turnID, segment := "", ""
	assistants := map[string]int{} // turn id -> index in out.turns
	final := map[string]bool{}     // the turn's text is a final answer
	pending := map[string]callRef{}
	threads := map[string]callRef{}
	answered := map[string]bool{}
	at := func(ref callRef) *toolCall { return &out.turns[ref.turn].ToolCalls[ref.call] }
	assistant := func(offset int, timestamp string, explicit string) int {
		id := firstNonEmptyString(explicit, turnID)
		if id == "" {
			if segment == "" {
				segment = fmt.Sprintf("history:%s:%d", session, offset)
			}
			id = segment
		}
		if index, ok := assistants[id]; ok {
			return index
		}
		out.turns = append(out.turns, historyTurn{Role: "assistant", SessionID: session, TurnID: id, Timestamp: timestamp, LineOffset: offset, ToolCalls: []toolCall{}, source: path, backend: "codex"})
		assistants[id] = len(out.turns) - 1
		return len(out.turns) - 1
	}
	add := func(index int, call toolCall) callRef {
		out.turns[index].ToolCalls = append(out.turns[index].ToolCalls, call)
		return callRef{turn: index, call: len(out.turns[index].ToolCalls) - 1}
	}
	for offset, entry := range entries {
		typ, _ := entry["type"].(string)
		payload, _ := entry["payload"].(map[string]any)
		timestamp, _ := entry["timestamp"].(string)
		switch typ {
		case "session_meta":
			if id, _ := payload["id"].(string); id != "" {
				session = id
			}
			out.role, _ = payload["agent_role"].(string)
			out.task = filepath.Base(stringField(payload, "agent_path"))
			if out.task == "." || out.task == "/" {
				out.task = ""
			}
			out.task = firstNonEmptyString(out.task, stringField(payload, "agent_nickname"))
			continue
		case "turn_context":
			if id, _ := payload["turn_id"].(string); id != "" {
				turnID = id
			}
			continue
		case "event_msg":
			if payload["type"] != "item_completed" {
				continue
			}
			item, _ := payload["item"].(map[string]any)
			explicit, _ := payload["turn_id"].(string)
			if item["type"] == "SubAgentActivity" && item["kind"] != "started" {
				if ref, ok := threads[stringField(item, "agent_thread_id")]; ok {
					switch item["kind"] {
					case "completed":
						at(ref).Status, at(ref).EndedAt = toolDone, msTime(payload["completed_at_ms"])
					case "interrupted", "failed", "errored":
						at(ref).Status, at(ref).EndedAt, at(ref).Error = toolFailed, msTime(payload["completed_at_ms"]), fmt.Sprint(item["kind"])
					}
				}
				continue
			}
			call, ok := codexItemCall(payload)
			if !ok {
				continue
			}
			ref := add(assistant(offset, firstNonEmptyString(call.StartedAt, timestamp), explicit), call)
			if call.thread != "" {
				threads[call.thread] = ref
			}
			continue
		case "response_item":
		default:
			continue
		}
		payloadType, _ := payload["type"].(string)
		switch payloadType {
		case "function_call", "custom_tool_call":
			name, _ := payload["name"].(string)
			if name == "" {
				name = "unknown"
			}
			args := payload["arguments"]
			if payloadType == "custom_tool_call" {
				args = payload["input"]
			}
			if text, ok := args.(string); ok {
				var parsed any
				if json.Unmarshal([]byte(text), &parsed) == nil {
					args = parsed
				}
			}
			id, _ := payload["call_id"].(string)
			pending[id] = add(assistant(offset, timestamp, ""), toolCall{ID: id, Name: name, Input: toolSummary(args), Status: toolRunning, StartedAt: timestamp})
			continue
		case "function_call_output", "custom_tool_call_output":
			id, _ := payload["call_id"].(string)
			if ref, ok := pending[id]; ok {
				answered[id] = true
				at(ref).Status, at(ref).EndedAt = toolDone, timestamp
			}
			continue
		case "message":
		default:
			continue
		}
		role, _ := payload["role"].(string)
		if role != "user" && role != "assistant" {
			continue
		}
		raw := contentText(payload["content"])
		text := raw
		if role == "user" {
			text = proto.StripRecall(text)
		}
		if text == "" {
			continue
		}
		if role == "user" {
			segment = ""
			out.turns = append(out.turns, historyTurn{Role: "user", Text: text, Timestamp: timestamp, SessionID: session, TurnID: fmt.Sprintf("history:%s:%d", session, offset), ToolCalls: []toolCall{}, LineOffset: offset,
				runtime: turnRuntime{backend: "codex", raw: raw}, source: path, backend: "codex"})
			continue
		}
		commentary := payload["phase"] == "commentary"
		index := assistant(offset, timestamp, "")
		turn := &out.turns[index]
		if commentary && final[turn.TurnID] {
			continue
		}
		final[turn.TurnID] = !commentary
		turn.Text, turn.Timestamp, turn.LineOffset = text, timestamp, offset
	}
	// With completed items recorded, a model-level call that got its output
	// is shown by the items it ran; only one still running stays.
	if items {
		for i := range out.turns {
			out.turns[i].ToolCalls = slices.DeleteFunc(out.turns[i].ToolCalls, func(call toolCall) bool {
				_, model := pending[call.ID]
				return model && call.thread == "" && answered[call.ID]
			})
		}
	}
	return out
}

func historyKey(turn historyTurn) string {
	return turn.Timestamp + "|" + turn.SessionID + "|" + fmt.Sprintf("%012d", turn.LineOffset)
}

func (h *Hub) handlePeerTranscript(w http.ResponseWriter, r *http.Request) {
	peer, binding, ok := h.historyPeer(w, r)
	if !ok {
		return
	}
	sessionID := r.URL.Query().Get("session_id")
	history := loadHistory(peer, binding, sessionID)
	limit := queryInt(r, "limit", 50, 1, 500)
	turns, next := pageHistory(history.Turns, limit, r.URL.Query().Get("before"))
	h.attachProvenance(r.Context(), turns)
	for i := range turns {
		if calls := withSubagents(&turns[i]); calls != nil {
			turns[i].ToolCalls = calls
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"turns": turns, "next_before": next, "history_status": history.Status, "history_backend": history.Backend, "history_message": history.Message, "history_source": historySource(binding), "repowire_session_id": bindingField(binding, func(b *state.SessionBinding) any { return b.RepowireSessionID }), "binding_status": bindingField(binding, func(b *state.SessionBinding) any { return b.Status }), "runtime_session_id": firstHistorySession(binding, sessionID)})
}
func pageHistory(turns []historyTurn, limit int, before string) ([]historyTurn, any) {
	filtered := turns
	if before != "" {
		if raw, err := base64.RawURLEncoding.DecodeString(before); err == nil {
			cursor := string(raw)
			filtered = []historyTurn{}
			for _, turn := range turns {
				if historyKey(turn) < cursor {
					filtered = append(filtered, turn)
				}
			}
		}
	}
	more := len(filtered) > limit
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	if more && len(filtered) > 0 {
		return filtered, base64.RawURLEncoding.EncodeToString([]byte(historyKey(filtered[len(filtered)-1])))
	}
	return filtered, nil
}

type timelineItem struct {
	ID         string       `json:"id"`
	Kind       string       `json:"kind"`
	Source     string       `json:"source"`
	Timestamp  string       `json:"timestamp"`
	SessionID  string       `json:"session_id"`
	TurnID     string       `json:"turn_id"`
	Role       string       `json:"role"`
	Text       string       `json:"text"`
	ToolCalls  []toolCall   `json:"tool_calls"`
	PeerID     any          `json:"peer_id"`
	Peer       any          `json:"peer"`
	EventIDs   []string     `json:"event_ids"`
	Provenance *Provenance  `json:"provenance,omitempty"` // user items only
	turn       *historyTurn // the history entry behind the item, when there is one
}

// withProvenance sets provenance on the user items among items: computed from
// the history entry behind each history item, in one record query. Realtime
// user items already carry theirs.
func (h *Hub) withProvenance(ctx context.Context, items []timelineItem) {
	var turns []historyTurn
	var at []int
	for i := range items {
		if items[i].Role == "user" && items[i].turn != nil {
			turns = append(turns, *items[i].turn)
			at = append(at, i)
		}
	}
	h.attachProvenance(ctx, turns)
	for k, i := range at {
		items[i].Provenance = turns[k].Provenance
	}
}

func (h *Hub) timeline(peer *proto.Peer, history historyResult, sessionID string) []timelineItem {
	items := []timelineItem{}
	final := map[string]bool{}
	// A user turn is read from history, which carries the runtime's fields
	// and the full text. Its live event's ids do not match history's, so each
	// live user event claims at most one history user turn: same session,
	// same text (whitespace collapsed, as the live path does), within
	// liveMatchWindow of it. A claimed event is dropped for its history copy;
	// any other stays, as unknown. This is a heuristic, not runtime item
	// identity: with a missing counterpart event or a delayed post it can pair
	// the wrong occurrence. Stable user item ids would make it exact.
	claim := newHistoryClaims(history.Turns)
	// An assistant turn's tool calls are read from history, which has the
	// whole tree (ids, status, subagents); a live event has only names. The
	// live hooks and history share the turn id, so history's copy is found
	// by it, and while a turn is still being written its history copy is
	// shown in place of the streamed deltas. The merged turn takes history's
	// time too: a live event carries the daemon's receive time, and one clock
	// per list keeps a prompt written while Stop was posting from sorting
	// above the turn it followed.
	assistants := map[string]*historyTurn{}
	for i := range history.Turns {
		if turn := &history.Turns[i]; turn.Role == "assistant" {
			assistants[turn.SessionID+":"+turn.TurnID] = turn
		}
	}
	for _, event := range h.reg.GetEvents() {
		typ, _ := event["type"].(string)
		if typ != "chat_turn" {
			continue
		}
		if !eventForPeer(event, peer) {
			continue
		}
		sid, _ := event["session_id"].(string)
		if sid == "" {
			sid = "legacy"
		}
		if sessionID != "" && sid != sessionID {
			continue
		}
		turnID, _ := event["turn_id"].(string)
		if turnID == "" {
			continue
		}
		role, _ := event["role"].(string)
		if role == "user" {
			text, _ := event["text"].(string)
			at, _ := event["timestamp"].(string)
			if claim(sid, text, at) {
				continue
			}
		}
		key := sid + ":" + turnID
		final[key] = true
		item := timelineEvent(event, sid, turnID)
		if role == "user" {
			item.Provenance = unknownProvenance(item.Text)
		} else if turn := assistants[key]; turn != nil {
			item.ToolCalls, item.turn = turn.ToolCalls, turn
			if turn.Timestamp != "" {
				item.Timestamp = turn.Timestamp
			}
		}
		items = append(items, item)
	}
	for i := range history.Turns {
		turn := &history.Turns[i]
		if sessionID != "" && turn.SessionID != sessionID {
			continue
		}
		if final[turn.SessionID+":"+turn.TurnID] {
			continue
		}
		items = append(items, timelineItem{ID: "history:" + turn.SessionID + ":" + turn.TurnID, Kind: "turn", Source: "history", Timestamp: turn.Timestamp, SessionID: turn.SessionID, TurnID: turn.TurnID, Role: turn.Role, Text: turn.Text, ToolCalls: turn.ToolCalls, EventIDs: []string{}, turn: turn})
	}
	hidden := maps.Clone(final)
	for key := range assistants {
		hidden[key] = true
	}
	items = append(items, h.deltaGroups(peer, sessionID, hidden)...)
	sort.Slice(items, func(i, j int) bool { return timelineKey(items[i]) < timelineKey(items[j]) })
	return items
}

// timelineKey is the timeline's sort order, and what its paging cursor names.
func timelineKey(item timelineItem) string {
	return sortableTime(item.Timestamp) + item.SessionID + item.TurnID
}

// sortableTime spells a wire time as fixed-width UTC, so times compare as
// strings. Live events carry RFC3339Nano, which drops trailing zeros: as
// written, ".1234Z" sorted after ".12345Z". A value that does not parse is
// returned as it is.
func sortableTime(at string) string {
	if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
		return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
	}
	return at
}

const (
	// timelineMax is the most items one timeline read returns.
	timelineMax = 500
	// aroundContext is how many items before an anchored turn a read adds.
	aroundContext = 5
)

// aroundLimit is how many of the newest items reach back to the turn named
// session_id:turn_id, with a little context before it; false when the turn
// is not within the newest timelineMax items.
func aroundLimit(items []timelineItem, around string) (int, bool) {
	for i := len(items) - 1; i >= 0 && len(items)-i <= timelineMax; i-- {
		if items[i].SessionID+":"+items[i].TurnID == around {
			return min(len(items)-i+aroundContext, timelineMax), true
		}
	}
	return 0, false
}

// pageTimeline returns the newest limit items of the sorted timeline that
// sort before the cursor (all of them without one), and the cursor of the
// next older page, or nil when nothing older is left.
func pageTimeline(items []timelineItem, limit int, before string) ([]timelineItem, any, error) {
	if before != "" {
		raw, err := base64.RawURLEncoding.DecodeString(before)
		if err != nil {
			return nil, nil, err
		}
		cut := sort.Search(len(items), func(i int) bool { return timelineKey(items[i]) >= string(raw) })
		items = items[:cut]
	}
	if len(items) <= limit {
		return items, nil, nil
	}
	items = items[len(items)-limit:]
	return items, base64.RawURLEncoding.EncodeToString([]byte(timelineKey(items[0]))), nil
}
func eventForPeer(event map[string]any, peer *proto.Peer) bool {
	if id, _ := event["peer_id"].(string); id != "" {
		return id == string(peer.PeerID)
	}
	name, _ := event["peer"].(string)
	return name == string(peer.DisplayName) || name == string(peer.PeerID)
}
func timelineEvent(event map[string]any, sid, turnID string) timelineItem {
	tools := []toolCall{}
	if values, ok := event["tool_calls"].([]any); ok {
		for _, raw := range values {
			item, _ := raw.(map[string]any)
			call := claudeCall(fmt.Sprint(item["name"]))
			call.Input = fmt.Sprint(item["input"])
			tools = append(tools, call)
		}
	}
	id, _ := event["id"].(string)
	timestamp, _ := event["timestamp"].(string)
	role, _ := event["role"].(string)
	text, _ := event["text"].(string)
	return timelineItem{ID: id, Kind: "turn", Source: "realtime", Timestamp: timestamp, SessionID: sid, TurnID: turnID, Role: role, Text: text, ToolCalls: tools, PeerID: event["peer_id"], Peer: event["peer"], EventIDs: []string{id}}
}
func (h *Hub) deltaGroups(peer *proto.Peer, sessionID string, hidden map[string]bool) []timelineItem {
	groups := map[string]*timelineItem{}
	for _, event := range h.reg.GetEvents() {
		if event["type"] != "chat_turn_delta" || !eventForPeer(event, peer) {
			continue
		}
		sid, _ := event["session_id"].(string)
		if sid == "" {
			sid = "legacy"
		}
		if sessionID != "" && sid != sessionID {
			continue
		}
		turnID, _ := event["turn_id"].(string)
		key := sid + ":" + turnID
		if turnID == "" || hidden[key] {
			continue
		}
		item := groups[key]
		if item == nil {
			item = &timelineItem{ID: "delta:" + key, Kind: "delta_group", Source: "realtime", SessionID: sid, TurnID: turnID, Role: "assistant", ToolCalls: []toolCall{}, EventIDs: []string{}, PeerID: event["peer_id"], Peer: event["peer"]}
			groups[key] = item
		}
		if timestamp, _ := event["timestamp"].(string); sortableTime(timestamp) > sortableTime(item.Timestamp) {
			item.Timestamp = timestamp
		}
		if id, _ := event["id"].(string); id != "" {
			item.EventIDs = append(item.EventIDs, id)
		}
		if kind, _ := event["kind"].(string); kind == "tool_use" {
			if call, ok := event["tool_call"].(map[string]any); ok {
				item.ToolCalls = append(item.ToolCalls, toolCall{Name: fmt.Sprint(call["name"]), Input: fmt.Sprint(call["input"])})
			}
		} else if text, _ := event["text"].(string); text != "" {
			if item.Text != "" {
				item.Text += "\n\n"
			}
			item.Text += text
		}
	}
	out := []timelineItem{}
	for _, item := range groups {
		if item.Text != "" || len(item.ToolCalls) > 0 {
			out = append(out, *item)
		}
	}
	return out
}
func (h *Hub) handlePeerTimeline(w http.ResponseWriter, r *http.Request) {
	peer, binding, ok := h.historyPeer(w, r)
	if !ok {
		return
	}
	sid := r.URL.Query().Get("session_id")
	history := loadHistory(peer, binding, sid)
	limit := queryInt(r, "limit", 100, 1, 500)
	all := h.timeline(peer, history, sid)
	before := r.URL.Query().Get("before")
	if around := r.URL.Query().Get("around"); around != "" {
		if before != "" {
			writeJSONError(w, http.StatusBadRequest, "one of before or around")
			return
		}
		n, ok := aroundLimit(all, around)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "turn "+around+" is not in this agent's newest "+strconv.Itoa(timelineMax)+" items")
			return
		}
		limit = max(limit, n)
	}
	items, next, err := pageTimeline(all, limit, before)
	if err != nil {
		writeJSONError(w, http.StatusUnprocessableEntity, "before is not a timeline cursor")
		return
	}
	h.withProvenance(r.Context(), items)
	for i := range items {
		if calls := withSubagents(items[i].turn); calls != nil {
			items[i].ToolCalls = calls
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"peer_id": peer.PeerID, "peer_name": peer.DisplayName, "session_id": nilIfEmpty(sid), "history_status": history.Status, "history_backend": history.Backend, "history_message": history.Message, "history_source": historySource(binding), "repowire_session_id": bindingField(binding, func(b *state.SessionBinding) any { return b.RepowireSessionID }), "binding_status": bindingField(binding, func(b *state.SessionBinding) any { return b.Status }), "runtime_session_id": firstHistorySession(binding, sid), "items": items, "next_before": next})
}
func (h *Hub) handleSearchPeerTimeline(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeJSONError(w, http.StatusUnprocessableEntity, "q is required")
		return
	}
	peer, binding, ok := h.historyPeer(w, r)
	if !ok {
		return
	}
	sid := r.URL.Query().Get("session_id")
	history := loadHistory(peer, binding, sid)
	items := h.timeline(peer, history, sid)
	limit := queryInt(r, "limit", 20, 1, 100)
	results := []map[string]any{}
	needle := strings.ToLower(query)
	for i := len(items) - 1; i >= 0 && len(results) < limit; i-- {
		lower := strings.ToLower(items[i].Text)
		index := strings.Index(lower, needle)
		if index < 0 {
			continue
		}
		start := index - 80
		if start < 0 {
			start = 0
		}
		end := index + len(query) + 80
		if end > len(items[i].Text) {
			end = len(items[i].Text)
		}
		snippet := items[i].Text[start:end]
		if start > 0 {
			snippet = "..." + snippet
		}
		if end < len(items[i].Text) {
			snippet += "..."
		}
		results = append(results, map[string]any{"cursor": items[i].SessionID + ":" + items[i].TurnID, "target_id": "turn-" + items[i].SessionID + "-" + items[i].TurnID, "item": i, "match": map[string]any{"start": index, "end": index + len(query), "snippet": snippet}})
	}
	// Provenance only for the items returned.
	found := make([]timelineItem, len(results))
	for k, result := range results {
		found[k] = items[result["item"].(int)]
	}
	h.withProvenance(r.Context(), found)
	for k := range results {
		results[k]["item"] = found[k]
	}
	degraded := history.Status != "available"
	message := ""
	if degraded {
		message = history.Message
	}
	writeJSON(w, http.StatusOK, map[string]any{"peer_id": peer.PeerID, "peer_name": peer.DisplayName, "query": query, "session_id": nilIfEmpty(sid), "history_status": history.Status, "history_backend": history.Backend, "history_message": history.Message, "history_source": historySource(binding), "degraded": degraded, "degradation_message": message, "repowire_session_id": bindingField(binding, func(b *state.SessionBinding) any { return b.RepowireSessionID }), "binding_status": bindingField(binding, func(b *state.SessionBinding) any { return b.Status }), "runtime_session_id": firstHistorySession(binding, sid), "results": results})
}
func queryInt(r *http.Request, key string, fallback, min, max int) int {
	value, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil {
		return fallback
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}
func historySource(binding *state.SessionBinding) string {
	if binding != nil {
		return "session_binding"
	}
	return "peer_path"
}
func bindingField(binding *state.SessionBinding, extract func(*state.SessionBinding) any) any {
	if binding == nil {
		return nil
	}
	return extract(binding)
}
func firstHistorySession(binding *state.SessionBinding, fallback string) any {
	if binding != nil && binding.RuntimeSessionID != nil {
		return *binding.RuntimeSessionID
	}
	return nilIfEmpty(fallback)
}

// collapseSpace is text with each run of whitespace made one space, trimmed.
func collapseSpace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// liveMatchWindow bounds how far apart a live user event and its history
// entry can be. The only live user events the timeline carries are the codex
// bridge's, posted as each user item completes.
const liveMatchWindow = 5 * time.Minute

// newHistoryClaims returns a function that pairs a live user event with one
// unclaimed history user turn (same session, same collapsed text, nearest in
// time within liveMatchWindow), reporting whether it found one.
func newHistoryClaims(turns []historyTurn) func(session, text, at string) bool {
	type candidate struct {
		at      time.Time
		claimed bool
	}
	byKey := map[string][]*candidate{}
	for _, turn := range turns {
		if turn.Role != "user" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, turn.Timestamp)
		if err != nil {
			continue
		}
		key := turn.SessionID + "\x00" + collapseSpace(turn.Text)
		byKey[key] = append(byKey[key], &candidate{at: at})
	}
	return func(session, text, at string) bool {
		when, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return false
		}
		var best *candidate
		for _, c := range byKey[session+"\x00"+collapseSpace(text)] {
			gap := when.Sub(c.at).Abs()
			if c.claimed || gap > liveMatchWindow {
				continue
			}
			if best == nil || gap < when.Sub(best.at).Abs() {
				best = c
			}
		}
		if best == nil {
			return false
		}
		best.claimed = true
		return true
	}
}
