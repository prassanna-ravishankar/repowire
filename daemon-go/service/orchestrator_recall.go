package service

// orchestrator_recall.go: the hints the daemon attaches to a message for an
// orchestrator from its own workspace notes (rfcs/orchestrator-recall.md).
//
// An entry is a memory file, keyed by its filename and frontmatter name and
// description, or a section of comms.md or projects.md, keyed by its heading.
// Only keys are matched: they are the curated summary of what an entry is
// about, while bodies match almost any long message on common words. A hit
// needs two informative key words in the message, a minimum IDF score, and a
// share of the key's weight, and an entry is not shown to the same peer again
// within the repeat window.

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
)

const (
	// A key word found in more than this share of entry bodies says nothing
	// about any one entry ("still", "across", "time").
	recallMaxBodyShare = 0.15
	// A hit's matched words carry at least this share of its key's weight, so
	// a long report does not match by sheer volume.
	recallMinCoverage  = 0.3
	recallSnippetRunes = 220
)

var (
	recallWordRE = regexp.MustCompile(`[\p{L}\p{N}]+`)
	recallStop   = map[string]bool{}
)

func init() {
	for _, w := range strings.Fields(`the and for are but not you your with this that from have has had was were will would can could should
		into onto than then them they their there here what when where which who why how all any each its our out off one two use used using via
		per also just only more most less very much many some such same other else ever never always about after before again over under
		between while because does did done doing make made get got set new now see let may might must yes ask ack reply message peer peers
		repowire please thanks need want like know think`) {
		recallStop[w] = true
	}
}

type recallEntry struct {
	label, snippet string
	key, body      map[string]bool
}

type recallHit struct {
	label, snippet string
	score          float64
}

// orchestratorRecall holds the settings and what was shown to whom. Its
// zero-value root means the default workspace, ~/.repowire/orchestrator.
type orchestratorRecall struct {
	settings config.OrchestratorRecallConfig
	root     string
	now      func() time.Time

	mu    sync.Mutex
	shown map[string]time.Time // target peer_id + "\x00" + entry label
}

func newOrchestratorRecall(settings config.OrchestratorRecallConfig) *orchestratorRecall {
	return &orchestratorRecall{settings: settings, now: time.Now, shown: map[string]time.Time{}}
}

// recallNote is the recall for one delivery. Its hits count as shown only
// once the delivery is accepted (Shown), so a queued or failed send does not
// use up the repeat window.
type recallNote struct {
	Text   string
	r      *orchestratorRecall
	peer   string
	labels []string
}

// For returns the recall for a message to target: Text holds one
// "- label: snippet" line per hit, or "". There is none for a target that is
// not an orchestrator, a scheduled or daemon-generated delivery, the
// orchestrator's own message, or a repowire:* sender.
func (r *orchestratorRecall) For(text string, from *proto.Peer, fromRaw string, target *proto.Peer, scheduled bool) recallNote {
	if r == nil || !r.settings.Enabled || target == nil || target.Role != proto.RoleOrchestrator || scheduled {
		return recallNote{}
	}
	if (from != nil && from.PeerID == target.PeerID) || strings.HasPrefix(fromRaw, "repowire:") {
		return recallNote{}
	}
	query := recallWords(text)
	if len(query) < 2 {
		return recallNote{}
	}
	hits := r.unseen(string(target.PeerID), rankRecall(r.entries(), query, float64(r.settings.MinScore)))
	if len(hits) == 0 {
		return recallNote{}
	}
	note := recallNote{r: r, peer: string(target.PeerID)}
	lines := make([]string, len(hits))
	for i, hit := range hits {
		lines[i] = "- " + hit.label + ": " + clipRunes(hit.snippet, recallSnippetRunes)
		note.labels = append(note.labels, hit.label)
	}
	note.Text = clipRunes(strings.Join(lines, "\n"), r.settings.MaxChars)
	return note
}

// Shown records the note's hits as shown to its peer. Two deliveries racing
// to the same peer may both show an entry; both did show it, so that is
// recorded once and harmless.
func (n recallNote) Shown() {
	if n.r == nil || n.r.settings.RepeatWindowSeconds <= 0 {
		return
	}
	now := n.r.now()
	n.r.mu.Lock()
	defer n.r.mu.Unlock()
	for _, label := range n.labels {
		n.r.shown[n.peer+"\x00"+label] = now
	}
}

// unseen drops hits shown to peer within the repeat window and keeps at most
// MaxHits. Old records are pruned here.
func (r *orchestratorRecall) unseen(peer string, hits []recallHit) []recallHit {
	window := time.Duration(r.settings.RepeatWindowSeconds) * time.Second
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, at := range r.shown {
		if now.Sub(at) >= window {
			delete(r.shown, key)
		}
	}
	out := []recallHit{}
	for _, hit := range hits {
		if r.settings.MaxHits > 0 && len(out) == r.settings.MaxHits {
			break
		}
		if _, seen := r.shown[peer+"\x00"+hit.label]; seen {
			continue
		}
		out = append(out, hit)
	}
	return out
}

func (r *orchestratorRecall) workspace() string {
	if r.root != "" {
		return r.root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".repowire", "orchestrator")
}

func (r *orchestratorRecall) read(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	if r.settings.MaxFileChars > 0 && len(raw) > r.settings.MaxFileChars {
		raw = raw[:r.settings.MaxFileChars]
	}
	return string(raw), true
}

// entries reads the workspace: a section per heading of comms.md and
// projects.md, and an entry per memory file other than the MEMORY.md index.
func (r *orchestratorRecall) entries() []recallEntry {
	root := r.workspace()
	out := []recallEntry{}
	for _, name := range []string{"comms.md", "projects.md"} {
		if content, ok := r.read(filepath.Join(root, name)); ok {
			out = append(out, recallSections(name, content)...)
		}
	}
	memory, _ := filepath.Glob(filepath.Join(root, "memory", "*.md"))
	sort.Strings(memory)
	for _, path := range memory {
		base := filepath.Base(path)
		if base == "MEMORY.md" {
			continue
		}
		content, ok := r.read(path)
		if !ok {
			continue
		}
		front := frontmatter(content)
		snippet := firstNonEmpty(front["description"], front["name"], firstProseLine(content))
		out = append(out, recallEntry{
			label:   "memory/" + base,
			snippet: snippet,
			key:     recallWords(strings.TrimSuffix(base, ".md") + " " + front["name"] + " " + front["description"]),
			body:    recallWords(content),
		})
	}
	return out
}

func recallSections(file, content string) []recallEntry {
	out := []recallEntry{}
	var heading string
	var body []string
	flush := func() {
		if heading != "" {
			out = append(out, recallEntry{label: file + " § " + heading, snippet: heading, key: recallWords(heading), body: recallWords(strings.Join(body, "\n"))})
		}
	}
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ") {
			flush()
			heading, body = strings.TrimSpace(strings.TrimLeft(line, "# ")), []string{line}
			continue
		}
		body = append(body, line)
	}
	flush()
	return out
}

// rankRecall scores each entry's key against the query (see the file comment)
// and returns the hits, best first.
func rankRecall(entries []recallEntry, query map[string]bool, minScore float64) []recallHit {
	n := float64(len(entries))
	keyDF, bodyDF := map[string]int{}, map[string]int{}
	for _, e := range entries {
		for w := range e.key {
			keyDF[w]++
		}
		for w := range e.body {
			bodyDF[w]++
		}
	}
	idf := func(w string) float64 { return math.Log((n + 1) / (float64(keyDF[w]) + 0.5)) }
	hits := []recallHit{}
	for _, e := range entries {
		var total, score float64
		matched := 0
		for w := range e.key {
			if float64(bodyDF[w]) > recallMaxBodyShare*n {
				continue
			}
			total += idf(w)
			if query[w] {
				score += idf(w)
				matched++
			}
		}
		if matched < 2 || score < minScore || score < recallMinCoverage*total {
			continue
		}
		hits = append(hits, recallHit{label: e.label, snippet: e.snippet, score: score})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score == hits[j].score {
			return hits[i].label < hits[j].label
		}
		return hits[i].score > hits[j].score
	})
	return hits
}

// recallWords is the set of words in s: letters and digits, so a filename
// splits on its underscores and dashes; at least 3 characters, not all
// digits, not a stopword.
func recallWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range recallWordRE.FindAllString(strings.ToLower(s), -1) {
		if utf8.RuneCountInString(w) < 3 || recallStop[w] || strings.Trim(w, "0123456789") == "" {
			continue
		}
		out[w] = true
	}
	return out
}

// frontmatter reads the top-level "key: value" lines of a leading --- block.
func frontmatter(content string) map[string]string {
	out := map[string]string{}
	if !strings.HasPrefix(content, "---\n") {
		return out
	}
	block, _, ok := strings.Cut(content[4:], "\n---")
	if !ok {
		return out
	}
	for _, line := range strings.Split(block, "\n") {
		if key, value, ok := strings.Cut(line, ":"); ok && key == strings.TrimSpace(key) && key != "" {
			out[key] = strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return out
}

func firstProseLine(content string) string {
	if strings.HasPrefix(content, "---\n") {
		if _, rest, ok := strings.Cut(content[4:], "\n---"); ok {
			content = rest
		}
	}
	for _, line := range strings.Split(content, "\n") {
		if line = strings.TrimSpace(strings.TrimLeft(line, "#-* ")); line != "" {
			return line
		}
	}
	return ""
}

func clipRunes(s string, most int) string {
	if most <= 0 || utf8.RuneCountInString(s) <= most {
		return s
	}
	runes := []rune(s)
	return string(runes[:most-1]) + "…"
}
