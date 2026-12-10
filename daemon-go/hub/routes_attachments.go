package hub

// routes_attachments.go owns the "attachments" HTTP route group: filesystem-
// backed file uploads referenced from mesh messages. Port of
// repowire/daemon/routes/attachments.py.
//
//	POST /attachments        multipart upload → {id, path, filename, size, content_type}
//	GET  /attachments/{id}   stream a previously-uploaded file by id-prefix (404 if absent)
//
// Files live under ~/.repowire/attachments. Limits (matching Python): 10MB per
// file (413), 200MB total directory cap (507), and expiry with other content
// under the retention policy (ExpireAttachments, a pass of the store's
// sweep): a file lives while a stored message still names it, and a
// content lifetime past its upload otherwise.

import (
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/state"
)

const (
	maxAttachmentFileSize = 10 * 1024 * 1024  // 10MB
	maxAttachmentDirSize  = 200 * 1024 * 1024 // 200MB
)

// AttachmentsDir returns ~/.repowire/attachments (created on demand by callers).
func AttachmentsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".repowire", "attachments")
	}
	return filepath.Join(home, ".repowire", "attachments")
}

func (h *Hub) registerAttachmentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /attachments", h.requireAuth(h.uploadAttachment))
	mux.HandleFunc("GET /attachments/{attachment_id}", h.requireAuth(h.getAttachment))
}

// attachmentDirSize totals the bytes used by the attachments dir. Best-effort.
func attachmentDirSize(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			total += info.Size()
		}
	}
	return total
}

func (h *Hub) uploadAttachment(w http.ResponseWriter, r *http.Request) {
	timeout := h.attachmentUploadTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(timeout)) != nil {
		writeError(w, http.StatusServiceUnavailable, "Attachment upload deadline unavailable")
		return
	}
	defer rc.SetReadDeadline(time.Time{})
	r.Body = http.MaxBytesReader(w, r.Body, maxAttachmentFileSize+64*1024)
	defer r.Body.Close()
	store, err := h.attachmentBindingStore(true)
	if err != nil {
		writeError(w, 500, "Attachment storage unavailable")
		return
	}
	admission, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err = store.acquire(admission); err != nil {
		writeError(w, 503, "Attachment upload busy or cancelled")
		return
	}
	defer store.release()
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err = r.ParseMultipartForm(8192); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, 413, "Attachment request exceeds limit")
		} else {
			writeError(w, 422, "Malformed or incomplete attachment upload")
		}
		return
	}
	if r.MultipartForm == nil || len(r.MultipartForm.Value) != 0 || len(r.MultipartForm.File) != 1 || len(r.MultipartForm.File["file"]) != 1 {
		writeError(w, 422, "Exactly one file part is required")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, 422, "Missing file part")
		return
	}
	defer file.Close()
	if header.Size > maxAttachmentFileSize {
		writeError(w, 413, "File exceeds 10 MiB limit")
		return
	}
	record, status, detail := h.publishAttachment(r.Context(), store, file, header.Filename, header.Header.Get("Content-Type"))
	if status != 0 {
		writeError(w, status, detail)
		return
	}
	writeJSON(w, 200, record.descriptor(store.bytesDir))
}

// publishAttachment puts one file in the store, as an upload here or from
// another machine (#1134) does: after retention has run, within its
// capacity. The caller holds the store's admission (acquire), taken before
// it reads the body. A non-zero status is the refusal.
func (h *Hub) publishAttachment(ctx context.Context, store *attachmentBindings, body io.Reader, filename, contentType string) (attachmentBindingRecord, int, string) {
	// The same owner admission serializes quota/publication with retention.
	if _, err := expireAttachments(ctx, store.bytesDir, h.attachmentRetention.ContentCutoff(time.Now()), h.attachmentRefs); err != nil {
		return attachmentBindingRecord{}, 503, "Attachment retention state unavailable"
	}
	if err := store.cleanupBindings(h.attachmentRetention.ContentCutoff(time.Now())); err != nil {
		return attachmentBindingRecord{}, 503, "Attachment binding state unavailable"
	}
	record, err := store.publish(ctx, body, filename, contentType)
	if errors.Is(err, errAttachmentCapacity) {
		return record, 507, "Attachment storage capacity reached"
	}
	if err != nil {
		return record, 500, "Attachment upload could not be published"
	}
	return record, 0, ""
}

// descriptor is how a message names a stored file: what an upload answers
// and what the recipient's frame lists.
func (r attachmentBindingRecord) descriptor(bytesDir string) map[string]any {
	return map[string]any{"id": r.InstanceID, "path": filepath.Join(bytesDir, r.Basename), "filename": r.Filename, "size": r.Size, "content_type": r.ContentType, "binding": r.attachmentBindingDescriptor}
}

func (h *Hub) getAttachment(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values(bindingVersionHeader)) > 0 || len(r.Header.Values(bindingStoreHeader)) > 0 || len(r.Header.Values(bindingInstanceHeader)) > 0 {
		h.getBoundAttachment(w, r)
		return
	}
	id := r.PathValue("attachment_id")
	if id == "" {
		writeError(w, 404, "Attachment not found")
		return
	}
	dir := AttachmentsDir()
	if attachmentRoot(dir) != nil {
		writeError(w, 404, "Attachment not found")
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		writeError(w, 404, "Attachment not found")
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.TrimSuffix(name, filepath.Ext(name)) != id {
			continue
		}
		file, err := openOwnedAttachment(dir, name, false)
		if err != nil {
			continue
		}
		defer file.Close()
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		info, err := file.Stat()
		if err != nil {
			break
		}
		http.ServeContent(w, r, name, info.ModTime(), file)
		return
	}
	writeError(w, 404, "Attachment not found")
}

func (h *Hub) getBoundAttachment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("attachment_id")
	if len(r.Header.Values(bindingVersionHeader)) != 1 || len(r.Header.Values(bindingStoreHeader)) != 1 || len(r.Header.Values(bindingInstanceHeader)) != 1 {
		writeError(w, 422, "Invalid attachment binding request")
		return
	}
	if r.Header.Get(bindingVersionHeader) != "1" || !canonicalAttachmentUUID(id) || r.Header.Get(bindingInstanceHeader) != id || !canonicalAttachmentUUID(r.Header.Get(bindingStoreHeader)) {
		writeError(w, 422, "Invalid attachment binding request")
		return
	}
	rc := http.NewResponseController(w)
	if rc.SetWriteDeadline(time.Now().Add(60*time.Second)) != nil {
		writeError(w, 503, "Attachment download deadline unavailable")
		return
	}
	defer rc.SetWriteDeadline(time.Time{})
	store, err := h.attachmentBindingStore(false)
	if err != nil || store == nil || store.id != r.Header.Get(bindingStoreHeader) {
		writeError(w, 404, "Bound attachment unavailable")
		return
	}
	select {
	case store.readers <- struct{}{}:
		defer func() { <-store.readers }()
	default:
		writeError(w, 503, "Attachment downloads busy")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	bytes, record, err := store.verifiedBytes(id)
	if err != nil {
		writeError(w, 404, "Bound attachment unavailable")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set(bindingVersionHeader, "1")
	w.Header().Set(bindingStoreHeader, store.id)
	w.Header().Set(bindingInstanceHeader, id)
	w.Header().Set(bindingSizeHeader, strconv.Itoa(len(bytes)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": attachmentExportName(record.Filename)}))
	w.Header().Set("Content-Length", strconv.Itoa(len(bytes)))
	w.WriteHeader(200)
	_, _ = w.Write(bytes)
}

// attachmentReferrer lists the attachments stored messages still carry
// (state.Store.AttachmentReferences).
type attachmentReferrer interface {
	AttachmentReferences(ctx context.Context) ([]state.AttachmentRef, error)
}

// WithRetention gives the attachment routes the retention policy, so an
// upload that would hit the directory cap can expire files first, and
// where the files' references live. A nil refs means no message holds one.
func (h *Hub) WithRetention(p state.RetentionPolicy, refs attachmentReferrer) *Hub {
	h.attachmentRetention, h.attachmentRefs = p, refs
	return h
}

// ExpireAttachments is the attachment files' retention pass, plugged into
// the store's sweep (state.RetentionPlugs). It runs after the tables, so the
// references it reads are the content the sweep kept. Best-effort.
func (h *Hub) ExpireAttachments(ctx context.Context, p state.RetentionPolicy, now time.Time) map[string]int {
	store, err := h.attachmentBindingStore(false)
	if err != nil {
		log.Print("retention: attachment binding state unavailable")
		return map[string]int{"attachments.delete": 0}
	}
	if store != nil {
		if err = store.acquire(ctx); err != nil {
			return map[string]int{"attachments.delete": 0}
		}
		defer store.release()
	}
	n, err := expireAttachments(ctx, AttachmentsDir(), p.ContentCutoff(now), h.attachmentRefs)
	if err == nil && store != nil {
		err = store.cleanupBindings(p.ContentCutoff(now))
	}
	if err != nil {
		log.Print("retention: attachment expiry incomplete")
	}
	return map[string]int{"attachments.delete": n}
}

// expireAttachments removes regular files in dir modified before cutoff
// that no stored message names. A file lives as long as the content that
// references it, so one uploaded long ago and attached to a new ask lasts
// as long as that ask's message (#573); a file nothing names goes a content
// lifetime after its upload. A zero cutoff keeps everything, and so does a
// failed lookup of the references. The references are read once, before
// the removals: a file already past the cutoff that a send names in that
// window, a few milliseconds, can still go. Closing it would mean holding
// every send path behind the sweep, which costs more than the window.
func expireAttachments(ctx context.Context, dir string, cutoff time.Time, refs attachmentReferrer) (int, error) {
	if cutoff.IsZero() {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, nil
	}
	named := map[string]bool{}
	if refs != nil {
		list, err := refs.AttachmentReferences(ctx)
		if err != nil {
			return 0, err
		}
		for _, r := range list {
			// An upload's id is its file's stem; its path ends in the file.
			if r.ID != "" {
				named[r.ID] = true
			}
			if r.Path != "" {
				named[filepath.Base(r.Path)] = true
			}
		}
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if named[name] || named[strings.TrimSuffix(name, filepath.Ext(name))] {
			continue
		}
		info, err := e.Info()
		if err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) && os.Remove(filepath.Join(dir, name)) == nil {
			n++
		}
	}
	return n, nil
}
