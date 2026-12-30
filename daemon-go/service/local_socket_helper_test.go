package service

// localSocket is the daemon's own tmux server in tests (TestMain pins
// LocalServerSocket to it): a peer registered from a pane there carries it.
func localSocket() *string {
	s := TestDaemonSocket
	return &s
}
