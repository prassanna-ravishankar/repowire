package hub

// remote_attachments.go carries attachments across machines (#1134): the
// local two-step, upload then send, over the relay hop. The source uploads
// each file to the target's own attachment store (POST /remote/attachments),
// then the ask or notify names the target's copies by instance id. The
// target builds every descriptor from its own records, so a sender never
// names a path on the target, and a source ships only files from its own
// store, never an arbitrary path.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/state"
)

// RemoteAttachmentsCapability is the machine descriptor's flag for a daemon
// that takes /remote/attachments and attachments on /remote/ask and
// /remote/notify. A target without it is refused before anything is sent:
// an older daemon would ignore the attachments field and deliver the text
// alone.
const RemoteAttachmentsCapability = "remote_attachments"

// maxRemoteAttachmentHeader bounds the JSON line that leads an upload.
const maxRemoteAttachmentHeader = 4 << 10

// remoteAttachmentHeader is the first line of a /remote/attachments body;
// the file's bytes follow its newline. (The relay forwards only a path and
// a body to another machine, so what a multipart form or a query string
// would carry rides here.)
type remoteAttachmentHeader struct {
	From        state.RemotePrincipal `json:"from"`
	ToPeer      string                `json:"to_peer"`
	Filename    string                `json:"filename"`
	ContentType string                `json:"content_type"`
	// InReplyTo names this machine's ask that the file answers (#1205):
	// the upload is authorized by that ask, not by reach.
	InReplyTo string `json:"in_reply_to,omitempty"`
}

// remoteAttachmentRef names a file in the target's attachment store.
type remoteAttachmentRef struct {
	ID string `json:"id"`
}

// remoteAttachmentReceipt is the target's answer to an upload.
type remoteAttachmentReceipt struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
}

// remoteAttachment stores one file uploaded from another machine for one of
// this machine's peers. The sender must be able to reach that peer, as its
// ask or notify must, so a peer that could not write to it cannot fill its
// store either. A file for a reply (in_reply_to) is authorized by the ask
// instead: an unsettled ask this machine sent to the calling machine, for
// its asker. An answer is owed to the asker whatever its circle is now, and
// the calling machine already lets only the ask's current holder reply. The
// store's limits are a local upload's.
func (h *Hub) remoteAttachment(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRemoteAttachmentHeader+maxAttachmentFileSize+1)
	defer r.Body.Close()
	in := bufio.NewReaderSize(r.Body, maxRemoteAttachmentHeader)
	line, err := in.ReadSlice('\n')
	var head remoteAttachmentHeader
	if err != nil || json.Unmarshal(line, &head) != nil {
		writeJSONError(w, http.StatusBadRequest, "malformed attachment header")
		return
	}
	if err := validPrincipal(head.From); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	if head.InReplyTo != "" {
		row, err := h.store.GetOutbound(r.Context(), head.InReplyTo)
		if err != nil || row.Machine != relay.RemoteMachine(r.Context()) || row.State == state.RemoteSettled || row.From.PeerID != head.ToPeer {
			writeJSONError(w, http.StatusNotFound, "no open ask "+head.InReplyTo+" from "+head.ToPeer+" held on your machine")
			return
		}
	} else if target, found := h.reg.GetPeer(proto.PeerID(head.ToPeer)); !found || !h.remoteTarget(head.From, target) {
		writeJSONError(w, http.StatusNotFound, "no reachable peer "+head.ToPeer+" for "+head.From.DisplayName)
		return
	}
	store, err := h.attachmentBindingStore(true)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Attachment storage unavailable")
		return
	}
	admission, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := store.acquire(admission); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Attachment upload busy or cancelled")
		return
	}
	defer store.release()
	data, err := io.ReadAll(io.LimitReader(in, maxAttachmentFileSize+1))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge) || len(data) > maxAttachmentFileSize:
		writeJSONError(w, http.StatusRequestEntityTooLarge, "File exceeds 10 MiB limit")
		return
	case err != nil:
		writeJSONError(w, http.StatusBadRequest, "Malformed or incomplete attachment upload")
		return
	}
	record, status, detail := h.publishAttachment(r.Context(), store, bytes.NewReader(data), head.Filename, head.ContentType)
	if status != 0 {
		writeJSONError(w, status, detail)
		return
	}
	writeJSON(w, http.StatusOK, remoteAttachmentReceipt{ID: record.InstanceID, Filename: record.Filename, Size: record.Size})
}

// boundAttachments turns a create's references into this machine's
// descriptors, each from this store's own record. An id this store does not
// hold refuses the whole create.
func (h *Hub) boundAttachments(refs []remoteAttachmentRef) ([]map[string]any, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	store, err := h.attachmentBindingStore(false)
	if err != nil || store == nil {
		return nil, errors.New("this machine has no attachment store")
	}
	out := make([]map[string]any, 0, len(refs))
	for _, ref := range refs {
		record, err := store.record(ref.ID)
		if err != nil {
			return nil, fmt.Errorf("attachment %s is not on this machine", ref.ID)
		}
		out = append(out, record.descriptor(store.bytesDir))
	}
	return out, nil
}

// localAttachment is one file of a send, read from this machine's store.
type localAttachment struct {
	record attachmentBindingRecord
	data   []byte
}

// attachmentInstance is the store instance id a send's attachment names:
// its binding's, or the id an upload here answered.
func attachmentInstance(a map[string]any) string {
	if b, ok := a["binding"].(map[string]any); ok {
		if id, _ := b["instance_id"].(string); id != "" {
			return id
		}
	}
	if b, ok := a["binding"].(attachmentBindingDescriptor); ok && b.InstanceID != "" {
		return b.InstanceID
	}
	id, _ := a["id"].(string)
	return id
}

// attachmentLabel names an attachment in a refusal.
func attachmentLabel(a map[string]any) string {
	for _, k := range []string{"filename", "name", "id", "path"} {
		if s, _ := a[k].(string); s != "" {
			return s
		}
	}
	return "attachment"
}

// attachmentsStay says why a note to the human with these attachments
// cannot go home and stays on this machine, or "" when it can go: home must
// take attachments, and each file must be one this machine can ship (an
// upload in its store). Before #1134 every such note stayed here.
func (h *Hub) attachmentsStay(ctx context.Context, home string, attachments []map[string]any) string {
	if len(attachments) == 0 {
		return ""
	}
	if ok, err := h.remoteHas(ctx, home, RemoteAttachmentsCapability); err != nil {
		return "home " + home + " could not be asked whether it takes attachments (" + err.Error() + ")"
	} else if !ok {
		return "home " + home + " runs an older version that cannot receive attachments"
	}
	store, err := h.attachmentBindingStore(false)
	for _, a := range attachments {
		if err != nil || store == nil {
			return "attachment " + attachmentLabel(a) + " is not in this machine's attachment store"
		}
		if _, err := store.record(attachmentInstance(a)); err != nil {
			return "attachment " + attachmentLabel(a) + " is not in this machine's attachment store"
		}
	}
	return ""
}

// shipAttachments uploads a send's attachments to the target machine before
// the send, all or nothing: the first that cannot be read here or does not
// reach the target refuses the send, naming the file and why, and no ask or
// notify goes out. Uploads that did land are unreferenced there and expire
// with the target's retention. It returns the target's references.
func (h *Hub) shipAttachments(ctx context.Context, from state.RemotePrincipal, machine string, target remotePeer, attachments []map[string]any) ([]remoteAttachmentRef, error) {
	return h.shipFiles(ctx, machine, remoteAttachmentHeader{From: from, ToPeer: target.PeerID}, attachments, sendShipping)
}

// shipping is what a refused upload says: which capability the target
// needs, and what was (not) done, for a send or for a reply.
type shipping struct {
	capability, cannot, nothing, instead string
}

var (
	sendShipping  = shipping{RemoteAttachmentsCapability, "attachments", "Nothing was sent", "Send text only, or update it"}
	replyShipping = shipping{RemoteReplyAttachmentsCapability, "a reply's attachments", "Nothing was sent and the ask stays open", "Reply without attachments, or update it"}
)

// shipFiles uploads attachments to machine, each under head (with its own
// filename and type), all or nothing.
func (h *Hub) shipFiles(ctx context.Context, machine string, head remoteAttachmentHeader, attachments []map[string]any, how shipping) ([]remoteAttachmentRef, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	if ok, err := h.remoteHas(ctx, machine, how.capability); err != nil || !ok {
		why := fmt.Sprintf("%s runs a version that cannot receive %s", machine, how.cannot)
		if err != nil {
			why = err.Error()
		}
		return nil, routeErr(http.StatusUnprocessableEntity, why+"; "+strings.ToLower(how.nothing[:1])+how.nothing[1:]+". "+how.instead)
	}
	store, err := h.attachmentBindingStore(false)
	if err != nil || store == nil {
		return nil, routeErr(http.StatusUnprocessableEntity, "attachment "+attachmentLabel(attachments[0])+" is not in this machine's attachment store; upload it first (POST /attachments). "+how.nothing)
	}
	// Every file is read before any leaves, so a missing one sends nothing.
	files := make([]localAttachment, 0, len(attachments))
	for _, a := range attachments {
		data, record, err := store.verifiedBytes(attachmentInstance(a))
		if err != nil {
			return nil, routeErr(http.StatusUnprocessableEntity, "attachment "+attachmentLabel(a)+" is not in this machine's attachment store; upload it first (POST /attachments). "+how.nothing)
		}
		files = append(files, localAttachment{record: record, data: data})
	}
	refs := make([]remoteAttachmentRef, 0, len(files))
	for _, f := range files {
		one := head
		one.Filename, one.ContentType = f.record.Filename, f.record.ContentType
		line, _ := json.Marshal(one)
		body := append(append(line, '\n'), f.data...)
		var receipt remoteAttachmentReceipt
		status, err := h.remote.machineRaw(ctx, machine, "/remote/attachments", body, &receipt)
		if err != nil {
			switch {
			case status != 0:
			case errors.Is(err, relay.ErrRelayDown):
				status = http.StatusServiceUnavailable
			case errors.Is(err, context.DeadlineExceeded):
				status = http.StatusGatewayTimeout
			default:
				status = http.StatusBadGateway
			}
			return nil, routeErr(status, fmt.Sprintf("attachment %s (%d bytes) did not reach %s: %v. %s", f.record.Filename, f.record.Size, machine, err, how.nothing))
		}
		refs = append(refs, remoteAttachmentRef{ID: receipt.ID})
	}
	return refs, nil
}
