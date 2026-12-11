package hub

// remote_reply_attachments.go carries a reply's files back across machines
// (#1205), on #1207's mechanism. The holder's machine uploads each file to
// the asker's machine before the ask closes, authorized there by the ask
// (in_reply_to), then the settlement names the asker machine's copies by id:
// pushed on /remote/settled and kept on both rows, so a lost push loses no
// files. The asker's machine builds every descriptor from its own records,
// and an id it no longer holds never refuses the settlement: the answer is
// delivered, and says how many files could not be found.

import (
	"context"
	"fmt"
	"net/http"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// RemoteReplyAttachmentsCapability is the machine descriptor's flag for a
// daemon that takes in_reply_to uploads and reply_attachments on a
// settlement. A holder refuses to send files to an asker machine without
// it: an older one would take the text and drop the files.
const RemoteReplyAttachmentsCapability = "remote_reply_attachments"

// shipReplyAttachments uploads a reply's files to the machine a remote ask
// came from, before the reply closes it, and keeps their references for
// guardRemoteClose. It runs under the ask's claim; done drops the references
// whether the close happened or not. A local ask, or a reply without files,
// ships nothing.
func (h *Hub) shipReplyAttachments(ctx context.Context, ask *service.Ask, attachments []map[string]any) (done func(), err error) {
	machine, asker, ok := proto.ParseRemotePeerID(ask.FromPeerID)
	if !ok || len(attachments) == 0 {
		return func() {}, nil
	}
	if h.remote == nil {
		return nil, routeErr(http.StatusServiceUnavailable, fmt.Sprintf("Ask %s came from %s, and this machine is not connected to it, so the reply's files cannot go. Nothing was sent and the ask stays open: reply without attachments, or try again once the relay is up.", ask.CorrelationID, machine))
	}
	from := state.RemotePrincipal{PeerID: string(ask.ToPeerID), DisplayName: string(ask.ToPeerName)}
	if holder, found := h.reg.GetPeer(ask.ToPeerID); found {
		from.DisplayName, from.Circle = string(holder.DisplayName), holder.Circle
	}
	refs, err := h.shipFiles(ctx, machine, remoteAttachmentHeader{From: from, ToPeer: asker, InReplyTo: ask.CorrelationID}, attachments, replyShipping)
	if err != nil {
		return nil, err
	}
	h.remote.setReplyRefs(ask.CorrelationID, refs)
	return func() { h.remote.setReplyRefs(ask.CorrelationID, nil) }, nil
}

// setReplyRefs keeps (or, with none, drops) the uploaded files of the reply
// closing ask cid.
func (m *remoteMesh) setReplyRefs(cid string, refs []remoteAttachmentRef) {
	m.refsMu.Lock()
	defer m.refsMu.Unlock()
	if len(refs) == 0 {
		delete(m.replyRefs, cid)
		return
	}
	if m.replyRefs == nil {
		m.replyRefs = map[string][]remoteAttachmentRef{}
	}
	m.replyRefs[cid] = refs
}

// takeReplyRefs is the uploaded files of the reply closing ask cid, if any.
func (m *remoteMesh) takeReplyRefs(cid string) []remoteAttachmentRef {
	if m == nil {
		return nil
	}
	m.refsMu.Lock()
	defer m.refsMu.Unlock()
	return m.replyRefs[cid]
}

func refIDs(refs []remoteAttachmentRef) []string {
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		ids = append(ids, r.ID)
	}
	return ids
}

func idRefs(ids []string) []remoteAttachmentRef {
	refs := make([]remoteAttachmentRef, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, remoteAttachmentRef{ID: id})
	}
	return refs
}

// replyFiles is a settled reply's files as this machine's descriptors, from
// its own store; missing counts the ids it no longer holds (expired since
// the upload, or never uploaded).
func (h *Hub) replyFiles(ids []string) (files []map[string]any, missing int) {
	if len(ids) == 0 {
		return nil, 0
	}
	store, err := h.attachmentBindingStore(false)
	if err != nil || store == nil {
		return nil, len(ids)
	}
	for _, id := range ids {
		record, err := store.record(id)
		if err != nil {
			missing++
			continue
		}
		files = append(files, record.descriptor(store.bytesDir))
	}
	return files, missing
}

// missingFilesNote is what a reply says about files that did not arrive.
func missingFilesNote(missing int) string {
	switch missing {
	case 0:
		return ""
	case 1:
		return "\n[1 attachment of this reply could not be found on this machine]"
	}
	return fmt.Sprintf("\n[%d attachments of this reply could not be found on this machine]", missing)
}
