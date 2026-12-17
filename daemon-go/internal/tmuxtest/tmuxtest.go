// Package tmuxtest gives a test its own tmux server, reachable only through
// an explicit socket path, so a test can never touch the live server that
// runs the mesh's agents.
//
// A tmux client without -S or -L picks its server from the environment: the
// socket named in $TMUX, else "default" under $TMUX_TMPDIR (or /tmp when that
// directory is missing). Tests run inside tmux panes, so a bare `tmux
// kill-server` in a test's cleanup reaches the live server. Here every call
// names the sandbox socket with -S, the code under test reaches tmux through a
// PATH shim that does the same, the sandbox refuses a socket that is the live
// server's, and kill-server runs only while the sandbox socket exists.
package tmuxtest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Server is one test's private tmux server.
type Server struct {
	// Socket is the server's socket path; every call names it with -S.
	Socket string
	// Dir is the sandbox directory holding the socket and the PATH shim.
	Dir string
	bin string
	t   testing.TB
	// refused are the sockets a bare client reached before New changed the
	// environment; cleanup never stops one of them.
	refused map[string]bool
	// admitted are other sandboxes the shim lets a caller name with -S.
	admitted []*Server
}

// Option adjusts New.
type Option func(*options)

type options struct{ followEnv bool }

// FollowEnv leaves bare `tmux` calls to the environment instead of the PATH
// shim, for code whose subject is how tmux reads $TMUX (hooks run inside a
// pane). The environment still points only at the sandbox: TMUX is cleared,
// and TMUX_TMPDIR is the sandbox directory, which outlives the server. A test
// that sets TMUX itself must point it at the sandbox (Server.TMUX) or at a
// path that does not exist.
func FollowEnv() Option { return func(o *options) { o.followEnv = true } }

// New prepares a private server for t, in a package whose TestMain runs
// Main (it fails the test otherwise): a short sandbox directory (macOS caps
// unix socket paths at 104 bytes), a tmux shim first on PATH that pins every
// bare `tmux` call to the sandbox socket with an empty config, TMUX and
// TMUX_PANE cleared and TMUX_TMPDIR set to the sandbox, so nothing falls back
// to the live server. The server itself starts with the first Run of
// new-session. Skips when tmux is not installed.
func New(t testing.TB, opts ...Option) *Server {
	t.Helper()
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	// Without Isolate, a test's environment restores go back to the caller's
	// TMUX (a live pane), where a goroutine that outlives the test would find
	// the live server.
	if os.Getenv(isolatedEnv) == "" {
		t.Fatal("tmuxtest: this package has no isolating TestMain; add\n\tfunc TestMain(m *testing.M) { os.Exit(tmuxtest.Main(m)) }")
	}
	bin, err := realTmux()
	if err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp(filepath.Dir(sandboxPrefix), filepath.Base(sandboxPrefix))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Socket: filepath.Join(dir, "sock"), Dir: dir, bin: bin, t: t, refused: LiveSockets()}
	if s.refused[s.Socket] {
		_ = os.RemoveAll(dir)
		t.Fatalf("tmuxtest: refusing socket %s: it is the live server's", s.Socket)
	}
	// Registered first, so it runs last: after kill-server below.
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	if !o.followEnv {
		shimDir := filepath.Join(dir, "bin")
		if err := os.Mkdir(shimDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.writeShim(); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("TMUX_TMPDIR", dir)
	if err := requireOwnTmpdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.kill)
	return s
}

// writeShim writes the PATH shim every bare `tmux` from the code under test
// reaches. It refuses to run once the sandbox is gone rather than let tmux
// create a fresh server somewhere else. It also refuses a caller's own global
// options: a later -S or -L would name another server. -u (tmuxcmd's UTF-8
// output) names none, so it passes through, and so does -S naming this
// sandbox's own socket (as written, or with symlinks resolved), or an
// admitted sandbox's (Admit), which then runs there.
func (s *Server) writeShim() error {
	cases := fmt.Sprintf("%s|%s) shift 2;;", shellQuote(s.Socket), shellQuote(canonicalSocket(s.Socket)))
	for _, o := range s.admitted {
		cases += fmt.Sprintf(" %s|%s) [ -d %s ] || { echo 'tmuxtest: sandbox %s is gone' >&2; exit 97; }; sock=%s; shift 2;;",
			shellQuote(o.Socket), shellQuote(canonicalSocket(o.Socket)), shellQuote(o.Dir), o.Dir, shellQuote(o.Socket))
	}
	shim := fmt.Sprintf("#!/bin/sh\n[ -d %s ] || { echo 'tmuxtest: sandbox %s is gone' >&2; exit 97; }\nu=\nsock=%s\nwhile :; do case \"$1\" in -u) u=-u; shift;; -S) case \"$2\" in %s *) echo \"tmuxtest: refusing global option -S $2\" >&2; exit 97;; esac;; *) break;; esac; done\ncase \"$1\" in -*) echo \"tmuxtest: refusing global option $1\" >&2; exit 97;; esac\nexec %s $u -S \"$sock\" -f /dev/null \"$@\"\n",
		shellQuote(s.Dir), s.Dir, shellQuote(s.Socket), cases, shellQuote(s.bin))
	return os.WriteFile(filepath.Join(s.Dir, "bin", "tmux"), []byte(shim), 0o700)
}

// Admit lets code under test reach other with an explicit -S, as it would
// reach a peer's pane on another tmux server; a bare call still reaches s.
// Both are sandboxes, so nothing reaches the live server.
func (s *Server) Admit(other *Server) {
	s.t.Helper()
	if s.refused[other.Socket] {
		s.t.Fatalf("tmuxtest: refusing to admit %s: it is the live server's", other.Socket)
	}
	s.admitted = append(s.admitted, other)
	if err := s.writeShim(); err != nil {
		s.t.Fatal(err)
	}
}

// realTmux is the tmux binary on PATH, past any earlier sandbox's shim: a
// second sandbox in the same test runs the real tmux, not the first's shim.
func realTmux() (string, error) {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || strings.HasPrefix(dir, sandboxPrefix) {
			continue
		}
		if bin, err := exec.LookPath(filepath.Join(dir, "tmux")); err == nil {
			return bin, nil
		}
	}
	return "", exec.ErrNotFound
}

func canonicalSocket(socket string) string {
	if d, err := filepath.EvalSymlinks(filepath.Dir(socket)); err == nil {
		return filepath.Join(d, filepath.Base(socket))
	}
	return socket
}

// requireOwnTmpdir fails unless TMUX_TMPDIR is dir, which tmuxtest just
// created, and dir exists now. A bare tmux whose TMUX_TMPDIR names a missing
// directory falls back to the live default socket, so this is checked in
// code before any tmux call, not left to convention.
func requireOwnTmpdir(dir string) error {
	if got := os.Getenv("TMUX_TMPDIR"); dir == "" || got != dir {
		return fmt.Errorf("tmuxtest: TMUX_TMPDIR is %q, not the sandbox directory %q", got, dir)
	}
	return requireSandboxTmpdir()
}

// requireSandboxTmpdir fails unless TMUX_TMPDIR names an existing directory
// tmuxtest created (a sandbox's, or Isolate's): checked before every Run.
func requireSandboxTmpdir() error {
	dir := os.Getenv("TMUX_TMPDIR")
	if !strings.HasPrefix(dir, sandboxPrefix) {
		return fmt.Errorf("tmuxtest: TMUX_TMPDIR is %q, not a directory tmuxtest created", dir)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("tmuxtest: TMUX_TMPDIR %s is not an existing directory: %v", dir, err)
	}
	return nil
}

// sandboxPrefix starts every directory tmuxtest creates.
const sandboxPrefix = "/tmp/rwtmux"

// Run runs tmux against the sandbox server and returns its trimmed output;
// an error carries tmux's diagnostic. Only new-session may run before the
// socket exists: anything else would have no server to talk to.
func (s *Server) Run(args ...string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("tmuxtest: no tmux command")
	}
	if strings.HasPrefix(args[0], "-") {
		// -S or -L would name another server, -f another config.
		return "", fmt.Errorf("tmuxtest: refusing global option %q: the sandbox names the server", args[0])
	}
	if args[0] != "new-session" && !s.exists() {
		return "", fmt.Errorf("tmuxtest: refusing %q: sandbox socket %s does not exist", args[0], s.Socket)
	}
	if err := requireSandboxTmpdir(); err != nil {
		return "", fmt.Errorf("refusing %q: %w", args[0], err)
	}
	cmd := exec.Command(s.bin, append([]string{"-S", s.Socket, "-f", "/dev/null"}, args...)...)
	cmd.Env = append(os.Environ(), "TMUX=", "TMUX_PANE=")
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, &Error{Args: args, Output: text, Err: err}
	}
	return text, nil
}

// Error is a tmux command that failed, with tmux's own diagnostic.
type Error struct {
	Args   []string
	Output string
	Err    error
}

func (e *Error) Error() string {
	return fmt.Sprintf("tmux %s: %v: %s", strings.Join(e.Args, " "), e.Err, e.Output)
}

func (e *Error) Unwrap() error { return e.Err }

// Start starts the server with a detached new-session given args (after -d).
// A host that cannot run a tmux server skips the test, since nothing about
// tmux placement can be checked there (#446). Two ways have been seen, both
// inside agent sandboxes: the server may not bind its socket ("error creating
// <sock> (Operation not permitted)", yet tmux 3.5a exits 0 and the server is
// gone at once), or a pane may get no terminal ("fork failed: Device not
// configured"). Start checks that the server answers, rather than trusting
// new-session's exit status.
func (s *Server) Start(args ...string) {
	s.t.Helper()
	out, err := s.Run(append([]string{"new-session", "-d"}, args...)...)
	if NoPTY(err) {
		s.t.Skipf("host cannot give a tmux pane a terminal: %v", err)
	}
	if err != nil {
		s.t.Fatalf("start tmux sandbox: %v", err)
	}
	if _, answer := s.Run("has-session"); answer != nil {
		if !s.exists() && strings.Contains(out, "error creating "+s.Socket) {
			s.t.Skipf("host cannot run a tmux server: %s", out)
		}
		s.t.Fatalf("tmux sandbox started but does not answer: %v (new-session said %q)", answer, out)
	}
}

// TMUX is the $TMUX value of a client inside this server, for code that
// must believe it runs in one of its panes.
func (s *Server) TMUX() string {
	s.t.Helper()
	out, err := s.Run("display-message", "-p", "#{socket_path},#{pid},0")
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

// NoPTY reports whether err is tmux failing to give a pane a terminal: its
// "fork failed" diagnostic (seen as "fork failed: Device not configured").
// For a tmuxtest Error only tmux's output is read, never the arguments.
func NoPTY(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	var te *Error
	if errors.As(err, &te) {
		msg = te.Output
	}
	return strings.Contains(msg, "fork failed")
}

// kill stops the sandbox's servers, and only them: by socket path, and only
// while that socket exists. Under FollowEnv a bare new-session may have
// started a second server at the sandbox's own default socket.
func (s *Server) kill() {
	// Not LiveSockets(): by now the environment points at the sandbox, whose
	// own default socket is exactly what must be stopped.
	live := s.refused
	for _, sock := range []string{s.Socket, filepath.Join(s.Dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")} {
		if !isSocket(sock) || live[sock] || !strings.HasPrefix(sock, s.Dir+string(os.PathSeparator)) {
			continue
		}
		cmd := exec.Command(s.bin, "-S", sock, "kill-server")
		cmd.Env = append(os.Environ(), "TMUX=", "TMUX_PANE=")
		_ = cmd.Run()
	}
}

func (s *Server) exists() bool { return isSocket(s.Socket) }

func isSocket(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

// Isolate points this test binary's environment away from the live tmux
// server, for TestMain: TMUX cleared and TMUX_TMPDIR an empty private
// directory, so a bare `tmux` anywhere in the package's tests, the code under
// test included, finds no server rather than the live one. TMUX_PANE is left
// alone: it names a pane but cannot reach a server by itself, and tests set it
// to exercise hooks. A test that changes TMUX is restored to this environment,
// not the caller's, so even a goroutine that outlives its test stays away
// from the live server. A test binary re-run as a child (a git hook, a
// subprocess test) reuses its parent's directory. Call the returned func
// after m.Run.
func Isolate() func() {
	if dir := os.Getenv(isolatedEnv); dir != "" && os.Getenv("TMUX") == "" && os.Getenv("TMUX_TMPDIR") == dir {
		if err := requireOwnTmpdir(dir); err != nil {
			panic(err.Error())
		}
		return func() {}
	}
	dir, err := os.MkdirTemp(filepath.Dir(sandboxPrefix), filepath.Base(sandboxPrefix)+"base")
	if err != nil {
		panic(fmt.Sprintf("tmuxtest: isolate: %v", err))
	}
	outside = envSockets()
	// Rex too: no test reaches the live rex server. A bare rex call fails
	// closed on a dead REX_SERVER (Repowire never starts one), and no test
	// runs inside the caller's rex block.
	for k, v := range map[string]string{"TMUX": "", "TMUX_TMPDIR": dir, isolatedEnv: dir, "REX_BLOCK": "", "REX_BIN_DIR": "", "REX_RUNTIME_DIR": dir, "REX_SERVER": "unix://" + filepath.Join(dir, "rex-dead.sock")} {
		if err := os.Setenv(k, v); err != nil {
			panic(fmt.Sprintf("tmuxtest: isolate: %v", err))
		}
	}
	if err := requireOwnTmpdir(dir); err != nil {
		panic(err.Error())
	}
	return func() {
		// A stray server some test started at the isolated default.
		sock := filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
		if bin, err := exec.LookPath("tmux"); err == nil && isSocket(sock) {
			_ = exec.Command(bin, "-S", sock, "kill-server").Run()
		}
		// A goroutine that outlived its test may still run a bare tmux until
		// the process exits. With TMUX_TMPDIR naming a missing directory,
		// tmux falls back to the live default socket; a TMUX naming a dead
		// socket fails closed instead, whatever TMUX_TMPDIR says.
		_ = os.Setenv("TMUX", deadSocket(dir))
		_ = os.RemoveAll(dir)
	}
}

// deadSocket is a TMUX value naming a socket that never exists, so a bare
// client fails rather than finding any server.
func deadSocket(dir string) string { return filepath.Join(dir, "gone") + ",0,0" }

// isolatedEnv carries Isolate's directory to child test processes.
const isolatedEnv = "REPOWIRE_TMUXTEST_ISOLATED"

// Main is a TestMain for packages whose code runs tmux: it runs the tests
// under Isolate.
func Main(m interface{ Run() int }) int {
	done := Isolate()
	defer done()
	return m.Run()
}

// LiveSockets are the socket paths a bare tmux client would reach from this
// process's environment: the one in $TMUX, and "default" under $TMUX_TMPDIR
// and the system temp dirs. A sandbox must never be one of them.
func LiveSockets() map[string]bool {
	live := envSockets()
	for p := range outside {
		live[p] = true
	}
	return live
}

// outside are the sockets a bare client reached before Isolate changed the
// environment: the live server stays refused after isolation.
var outside = map[string]bool{}

func envSockets() map[string]bool {
	live := map[string]bool{}
	add := func(p string) {
		if p == "" {
			return
		}
		live[p] = true
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			live[resolved] = true
		}
	}
	if v := os.Getenv("TMUX"); v != "" {
		add(strings.SplitN(v, ",", 2)[0])
	}
	uid := fmt.Sprintf("tmux-%d", os.Getuid())
	for _, base := range []string{os.Getenv("TMUX_TMPDIR"), "/tmp", "/private/tmp"} {
		if base != "" {
			add(filepath.Join(base, uid, "default"))
		}
	}
	return live
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
