package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Pane names a place an agent runs in: a tmux pane, whose id (%N) is unique
// only within one tmux server, so the server's socket is part of the name
// (#1033), or a rex block ("block:<uuid>", IsRexBlock), whose Socket is its
// rex server's address. An empty Socket is a place whose server is not known:
// a peer registered by a hook from before tmux_socket, or a caller with no
// $TMUX.
type Pane struct {
	Socket string
	ID     string
}

// PaneOf is the pane id in socket's server, the socket made canonical.
func PaneOf(socket, id string) Pane { return Pane{Socket: CanonicalSocket(socket), ID: id} }

// PeerPane is the pane a peer holds, or the zero Pane.
func PeerPane(p *Peer) Pane {
	var pane Pane
	if p == nil {
		return pane
	}
	if p.PaneID != nil {
		pane.ID = *p.PaneID
	}
	if p.TmuxSocket != nil {
		pane.Socket = *p.TmuxSocket
	}
	return pane
}

// Matches reports whether held (a peer's pane) and want name the same pane.
// The ids must be equal; so must the sockets when both are known. When
// either is unknown the ids alone decide, as before sockets were recorded,
// and legacy reports that the match rested on that.
func (held Pane) Matches(want Pane) (match, legacy bool) {
	if held.ID == "" || held.ID != want.ID {
		return false, false
	}
	if held.Socket == "" || want.Socket == "" {
		return true, true
	}
	return held.Socket == want.Socket, false
}

// Same reports whether a and b are one pane on one known server: the ids
// equal and both sockets known and equal. Unlike Matches it never decides on
// the id alone, so destructive control and hook takeover use it (#1399).
func (a Pane) Same(b Pane) bool {
	return a.ID != "" && a.ID == b.ID && a.Socket != "" && b.Socket != "" &&
		CanonicalSocket(a.Socket) == CanonicalSocket(b.Socket)
}

// PaneToken names a pane's local hook state (lock, metadata, pid, streamer,
// birth certificate): a hash of its server's canonical socket, then the
// pane's number, or a rex block's uuid. Pane ids are unique only within one
// tmux server, so a bare number would let two servers' same-numbered panes
// share state (#1399). "" for a pane whose server or id is not known, or whose
// id is neither %N nor block:<uuid>: such a pane has no pane-scoped state.
func PaneToken(p Pane) string {
	if p.Socket == "" {
		return ""
	}
	n, ok := strings.CutPrefix(p.ID, "%")
	if !ok {
		n, ok = strings.CutPrefix(p.ID, RexBlockPrefix)
		if !ok || !isUUID(n) {
			return ""
		}
	} else if n == "" || strings.Trim(n, "0123456789") != "" {
		return ""
	}
	sum := sha256.Sum256([]byte(CanonicalSocket(p.Socket)))
	return hex.EncodeToString(sum[:8]) + "-" + n
}

// RexBlockPrefix starts every rex block id. Pane ids from tmux start with
// "%", so a place id alone says which Container plug owns it.
const RexBlockPrefix = "block:"

// IsRexBlock reports whether id names a rex block rather than a tmux pane.
func IsRexBlock(id string) bool { return strings.HasPrefix(id, RexBlockPrefix) }

// RexWindowPrefix starts every rex window id; tmux window ids start with "@".
const RexWindowPrefix = "window:"

// IsRexPlace reports whether id names a rex block or a rex window: a place
// the rex Container plug owns.
func IsRexPlace(id string) bool { return IsRexBlock(id) || strings.HasPrefix(id, RexWindowPrefix) }

// RexWindowOfCircle is the rex window a window-boundary circle names
// (window-<uuid>), or "" for any other circle.
func RexWindowOfCircle(circle string) string {
	if uuid, ok := strings.CutPrefix(circle, "window-"); ok && isUUID(uuid) {
		return RexWindowPrefix + uuid
	}
	return ""
}

// isUUID reports whether s is a canonical uuid (8-4-4-4-12 hex digits).
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !strings.ContainsRune("0123456789abcdef", c):
			return false
		}
	}
	return true
}

// CanonicalSocket makes a tmux socket path comparable across the ways it is
// spelled: symlinks resolved (on macOS /tmp is /private/tmp, and $TMUX and
// tmux's #{socket_path} can differ by that alone), then cleaned. Of a path
// that does not exist yet (the server gone, or not started) the longest
// existing prefix is resolved.
func CanonicalSocket(path string) string {
	path = strings.TrimSpace(path)
	if path == "" || strings.Contains(path, "://") {
		return path // a rex server address is a URL, already canonical
	}
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// SocketFromTMUX is the socket path in a $TMUX value ("socket,pid,session"),
// canonical, or "" outside tmux.
func SocketFromTMUX(tmux string) string {
	socket, _, _ := strings.Cut(tmux, ",")
	return CanonicalSocket(socket)
}

// EnvTmuxSocket is the socket of the tmux server this process runs in, from
// $TMUX, or "" outside tmux. Clients send it with a pane id; unlike
// TmuxServerSocket it never guesses.
func EnvTmuxSocket() string { return SocketFromTMUX(os.Getenv("TMUX")) }

// PaneLookupPath is the daemon path that resolves pane id, in this process's
// tmux server (for a rex block, its $REX_SERVER), to its peer.
func PaneLookupPath(id string) string {
	socket := EnvTmuxSocket()
	if IsRexBlock(id) {
		socket = os.Getenv("REX_SERVER")
	}
	return Pane{Socket: socket, ID: id}.LookupPath()
}

// LookupPath is the daemon path that resolves p, on its own server when p
// names one, to its peer.
func (p Pane) LookupPath() string {
	path := "/peers/by-pane/" + url.PathEscape(p.ID)
	if p.Socket != "" {
		path += "?tmux_socket=" + url.QueryEscape(p.Socket)
	}
	return path
}

// validCircleID reports whether s matches ^[a-zA-Z0-9._-]+$ within 64
// characters, the daemon's rule for a circle id.
func validCircleID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// RexCircle is the circle of a rex block: its session's (RexSessionCircle)
// under the session boundary, its tab's under the window one.
func RexCircle(boundary CircleBoundary, label, windowID string) string {
	if boundary == CircleBoundarySession {
		label = RexSessionCircle(label)
	}
	return TmuxCircle(boundary, label, windowID)
}

// RexSessionCircle is the circle a rex session's label names under the
// session boundary: the label itself when it is a valid circle id, else the
// label with each run of other characters made one "-" (rex accepts labels
// such as "Client Work"; a circle id matches ^[a-zA-Z0-9._-]+$ and is at most
// 64 characters), trimmed of "-" at its ends and cut to 64. A label with no
// valid character is "rex-" and 8 hex digits of its hash. Hook detection, the daemon's probe,
// rename handling and spawn's session lookup all derive it here, so they
// agree (#1493).
func RexSessionCircle(label string) string {
	if validCircleID(label) {
		return label // a valid id is its own circle, even with "-" at an end
	}
	var b strings.Builder
	dash := false
	for _, r := range label {
		if r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	circle := strings.Trim(b.String(), "-")
	if len(circle) > 64 {
		circle = strings.TrimRight(circle[:64], "-")
	}
	if circle == "" && label != "" {
		// No valid character (a label such as "日本"): a stable id from the
		// label itself, so every site derives the same circle.
		sum := sha256.Sum256([]byte(label))
		circle = "rex-" + hex.EncodeToString(sum[:4])
	}
	return circle
}
