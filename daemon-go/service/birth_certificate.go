package service

import (
	"context"
	"time"

	"github.com/repowire/repowire/daemon-go/birthcert"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// IssueBirthCertificate proves a runtime the daemon started itself, such as
// an ACP agent, where no hook registers it: it mints p's certificate bound to
// the agent process agentPID and its project path, and keeps it where that
// agent's MCP shim, its child, looks for it by parent pid. The shim then
// proves p exactly as a hook-registered runtime's shim does. Issue it again,
// at a turn's start, once the certificate is past half its life.
func IssueBirthCertificate(ctx context.Context, store *state.Store, p *proto.Peer, path, runtimeSessionID string, agentPID int) (map[string]any, error) {
	session := &runtimeSessionID
	if runtimeSessionID == "" {
		session = nil
	}
	metadata := map[string]any{"circle": p.Circle, "role": string(p.Role)}
	cert, err := store.MintBirthCertificate(ctx, string(p.PeerID), string(p.DisplayName), string(p.Backend),
		&path, session, nil, &agentPID, nil, metadata, 0, time.Time{})
	if err != nil {
		return nil, err
	}
	envelope := cert.Envelope()
	if err := birthcert.Write(string(p.Backend), agentPID, "daemon", envelope); err != nil {
		return nil, err
	}
	return envelope, nil
}
