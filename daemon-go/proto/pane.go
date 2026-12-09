package proto

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Pane names a tmux pane: its id (%N) is unique only within one tmux server,
// so the server's socket is part of the name (#1033). An empty Socket is a
// pane whose server is not known: a peer registered by a hook from before
// tmux_socket, or a caller with no $TMUX.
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

// CanonicalSocket makes a tmux socket path comparable across the ways it is
// spelled: symlinks resolved (on macOS /tmp is /private/tmp, and $TMUX and
// tmux's #{socket_path} can differ by that alone), then cleaned. Of a path
// that does not exist yet (the server gone, or not started) the longest
// existing prefix is resolved.
func CanonicalSocket(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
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

// TmuxServerSocket is the socket of the tmux server a plain `tmux` command
// from this process reaches, by tmux's own rule: the one in $TMUX, else
// "default" in tmux-UID under $TMUX_TMPDIR (or /tmp). Canonical. The daemon's
// spawned panes live there; a hook or the CLI in a pane names its own server.
func TmuxServerSocket() string {
	if socket := SocketFromTMUX(os.Getenv("TMUX")); socket != "" {
		return socket
	}
	dir := os.Getenv("TMUX_TMPDIR")
	if dir == "" {
		dir = "/tmp"
	}
	return CanonicalSocket(filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default"))
}

// EnvTmuxSocket is the socket of the tmux server this process runs in, from
// $TMUX, or "" outside tmux. Clients send it with a pane id; unlike
// TmuxServerSocket it never guesses.
func EnvTmuxSocket() string { return SocketFromTMUX(os.Getenv("TMUX")) }

// PaneLookupPath is the daemon path that resolves pane id, in this process's
// tmux server, to its peer.
func PaneLookupPath(id string) string {
	path := "/peers/by-pane/" + url.PathEscape(id)
	if socket := EnvTmuxSocket(); socket != "" {
		path += "?tmux_socket=" + url.QueryEscape(socket)
	}
	return path
}

// LocalPane is pane id in the server TmuxServerSocket names.
func LocalPane(id string) Pane { return Pane{Socket: TmuxServerSocket(), ID: id} }
