package acp

import (
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/acptest"
)

// TestMain doubles as the fake agent's process: re-executed with
// acptest.Env set, the test binary speaks ACP on its stdio.
func TestMain(m *testing.M) {
	acptest.RunIfAgent()
	os.Exit(m.Run())
}

// pipedClient connects a Client to an in-process fake agent.
func pipedClient(t *testing.T, h Handler) *Client {
	t.Helper()
	agentIn, clientOut := io.Pipe()
	clientIn, agentOut := io.Pipe()
	go func() {
		acptest.Agent(agentIn, agentOut)
		_ = agentOut.Close()
	}()
	t.Cleanup(func() { _ = clientOut.Close(); _ = agentIn.Close() })
	return NewClient(clientIn, clientOut, h)
}

// transcript collects updates safely.
type transcript struct {
	mu    sync.Mutex
	parts []string
}

func (tr *transcript) add(u Update) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.parts = append(tr.parts, u.SessionID+":"+u.Kind+":"+u.Text)
}

func (tr *transcript) String() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return strings.Join(tr.parts, "|")
}
