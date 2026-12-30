package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/state"
)

// An ACP agent keeps its history to itself, so the plug writes a transcript
// per session, daemon-owned, for the history reader (hub/acp_history.go):
// one JSON object per line, each with "type" and "ts".
//
//	{"type":"prompt","turn_id","kind":"delivery"|"reminder","text","message_id","correlation_id"}
//	{"type":"update","turn_id","update":<the ACP session/update, as sent>}
//	{"type":"turn_end","turn_id","stop_reason","error"}
//
// Every line also carries "session_id". Replayed history (session/load) is
// not written again: it is already here.

// ACPSourceScheme is the runtime_source_uri scheme of an ACP transcript:
// acp-jsonl:///<file>, relative to ACPTranscriptDir.
const ACPSourceScheme = "acp-jsonl"

// ACPTranscriptDir holds the plug's transcripts, beside the daemon's config.
func ACPTranscriptDir() string { return filepath.Join(filepath.Dir(config.Path()), "acp") }

var safeSessionName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ACPTranscriptName is the session's transcript file name: the session id
// when it is a safe file name, as agents' UUIDs are, else its hash.
func ACPTranscriptName(session string) string {
	if safeSessionName.MatchString(session) && session != "." && session != ".." {
		return session + ".jsonl"
	}
	return fmt.Sprintf("%x.jsonl", sha256.Sum256([]byte(session)))
}

// ACPSourceURI is the session's transcript as a runtime_source_uri.
func ACPSourceURI(session string) string {
	return ACPSourceScheme + ":///" + ACPTranscriptName(session)
}

// acpNoise are updates the history has no use for.
var acpNoise = map[string]bool{"usage_update": true, "available_commands_update": true}

type acpTranscript struct {
	mu      sync.Mutex
	f       *os.File
	session string
}

// openTranscripts are the transcript files a peer of this daemon holds
// open. The retention sweep never deletes one: a session whose binding is
// not active yet (a re-adopt before its publish) may still be writing to it.
// acpTranscriptsMu orders an open with a sweep's deletion.
var (
	acpTranscriptsMu sync.Mutex
	openTranscripts  = map[string]int{}
)

// openACPTranscript opens the session's transcript to append to. A failure
// is logged and the session runs without one: its history then says so.
func openACPTranscript(session string) *acpTranscript {
	acpTranscriptsMu.Lock()
	defer acpTranscriptsMu.Unlock()
	dir := ACPTranscriptDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("acp: transcript dir: %v", err)
		return nil
	}
	f, err := os.OpenFile(filepath.Join(dir, ACPTranscriptName(session)), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("acp: transcript for %s: %v", session, err)
		return nil
	}
	openTranscripts[ACPTranscriptName(session)]++
	return &acpTranscript{f: f, session: session}
}

func (t *acpTranscript) write(line map[string]any) {
	if t == nil {
		return
	}
	line["ts"] = time.Now().UTC().Format(time.RFC3339Nano)
	line["session_id"] = t.session
	raw, err := json.Marshal(line)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.f == nil {
		return
	}
	if _, err := t.f.Write(append(raw, '\n')); err != nil {
		log.Printf("acp: transcript write for %s: %v", t.session, err)
	}
}

func (t *acpTranscript) close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.f != nil {
		_ = t.f.Close()
		t.f = nil
		acpTranscriptsMu.Lock()
		name := ACPTranscriptName(t.session)
		if openTranscripts[name]--; openTranscripts[name] <= 0 {
			delete(openTranscripts, name)
		}
		acpTranscriptsMu.Unlock()
	}
}

// acpActiveSessions lists the sessions the plug may take back.
type acpActiveSessions interface {
	ActiveBindingsOf(ctx context.Context, container string) ([]*state.SessionBinding, error)
}

// ExpireACPTranscripts is the retention pass (rfcs/retention.md) for the
// plug's transcripts. A transcript lives while its session can come back,
// that is while an active binding names it, then one content lifetime
// past its last write: a killed (archived) or lost session's history stays
// readable for retention.content_days, and a file no binding names goes on
// the same clock. A zero cutoff keeps everything, and so does a failed
// lookup of the bindings.
func ExpireACPTranscripts(bindings acpActiveSessions) func(context.Context, state.RetentionPolicy, time.Time) map[string]int {
	return func(ctx context.Context, p state.RetentionPolicy, now time.Time) map[string]int {
		n, err := expireACPTranscripts(ctx, ACPTranscriptDir(), p.ContentCutoff(now), bindings)
		if err != nil {
			log.Printf("retention: acp transcripts kept: %v", err)
		}
		return map[string]int{"acp_transcripts.delete": n}
	}
}

func expireACPTranscripts(ctx context.Context, dir string, cutoff time.Time, bindings acpActiveSessions) (int, error) {
	if cutoff.IsZero() {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, nil
	}
	// The bindings are read under the lock that orders opens and closes: a
	// transcript is opened before its binding goes active and closed after
	// it ends, so under one lock it is always covered by one or the other.
	acpTranscriptsMu.Lock()
	defer acpTranscriptsMu.Unlock()
	active, err := bindings.ActiveBindingsOf(ctx, ACPInProcess)
	if err != nil {
		return 0, err
	}
	live := map[string]bool{}
	for _, b := range active {
		if b.RuntimeSessionID != nil {
			live[ACPTranscriptName(*b.RuntimeSessionID)] = true
		}
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if live[name] || openTranscripts[name] > 0 || filepath.Ext(name) != ".jsonl" {
			continue
		}
		info, err := e.Info()
		if err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) && os.Remove(filepath.Join(dir, name)) == nil {
			n++
		}
	}
	return n, nil
}
