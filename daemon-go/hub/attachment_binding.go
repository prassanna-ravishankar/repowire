package hub

// This private association belongs to uploads, not a general artifact catalog.
// No record is served by the legacy attachment-directory scanner.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const attachmentBindingVersion = 1
const maxAttachmentBindingRecords = 2048
const maxAttachmentBindingRecord = 2048
const bindingVersionHeader = "X-Repowire-Attachment-Binding-Version"
const bindingStoreHeader = "X-Repowire-Attachment-Store"
const bindingInstanceHeader = "X-Repowire-Attachment-Instance"
const bindingSizeHeader = "X-Repowire-Attachment-Size"

var errAttachmentBinding = errors.New("attachment binding unavailable")
var errAttachmentCapacity = errors.New("attachment storage capacity reached")

type attachmentBindingDescriptor struct {
	Version    int    `json:"version"`
	StoreID    string `json:"store_id"`
	InstanceID string `json:"instance_id"`
}
type attachmentBindingRecord struct {
	attachmentBindingDescriptor
	Basename    string    `json:"basename"`
	Size        int64     `json:"byte_size"`
	SHA256      string    `json:"sha256"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	UploadedAt  time.Time `json:"uploaded_at"`
}
type attachmentBindings struct {
	bytesDir, privateDir, instancesDir, id string
	admission                              chan struct{}
	readers                                chan struct{}
	// Private injected filesystem seam lets tests prove publication sync order.
	syncDirectory func(string) error
	syncFile      func(*os.File) error
	newID         func() string
}

func canonicalAttachmentUUID(s string) bool {
	u, e := uuid.Parse(s)
	return e == nil && u.String() == s && u.Version() == 4 && u.Variant() == uuid.RFC4122
}
func syncAttachmentDirectory(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return errAttachmentBinding
	}
	defer f.Close()
	return f.Sync()
}
func privateAttachmentDir(path string, create bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) && create {
		if err = os.Mkdir(path, 0700); err != nil {
			return errAttachmentBinding
		}
		if err = syncAttachmentDirectory(filepath.Dir(path)); err != nil {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return errAttachmentBinding
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Geteuid() {
		return errAttachmentBinding
	}
	return nil
}

// attachmentRoot rejects an explicitly redirected or foreign-owned storage root.
// It does not defend against a hostile same-UID ancestor replacement race.
func attachmentRoot(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errAttachmentBinding
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errAttachmentBinding
	}
	return nil
}

// openOwnedAttachment checks the root and opens the checked regular leaf once.
func openOwnedAttachment(dir, name string, private bool) (*os.File, error) {
	if err := attachmentRoot(dir); err != nil {
		return nil, err
	}
	if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, "/\\") {
		return nil, errAttachmentBinding
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, errAttachmentBinding
	}
	defer root.Close()
	before, e := root.Lstat(name)
	if e != nil || !before.Mode().IsRegular() {
		return nil, errAttachmentBinding
	}
	st, ok := before.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		return nil, errAttachmentBinding
	}
	if private && before.Mode().Perm()&0077 != 0 {
		return nil, errAttachmentBinding
	}
	f, e := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, errAttachmentBinding
	}
	after, e := f.Stat()
	if e != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		f.Close()
		return nil, errAttachmentBinding
	}
	return f, nil
}
func boundedAttachmentJSON(dir, name string, dst any) error {
	f, e := openOwnedAttachment(dir, name, true)
	if e != nil {
		return e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, maxAttachmentBindingRecord+1))
	if e != nil || len(b) > maxAttachmentBindingRecord {
		return errAttachmentBinding
	}
	if json.Unmarshal(b, dst) != nil {
		return errAttachmentBinding
	}
	return nil
}
func newAttachmentBindings(bytesDir, privateDir string, create bool) (*attachmentBindings, error) {
	if _, e := os.Lstat(privateDir); os.IsNotExist(e) && !create {
		return nil, nil
	}
	if e := privateAttachmentDir(privateDir, create); e != nil {
		return nil, e
	}
	instances := filepath.Join(privateDir, "instances")
	if e := privateAttachmentDir(instances, create); e != nil {
		return nil, e
	}
	var identity struct {
		Version int    `json:"version"`
		StoreID string `json:"store_id"`
	}
	identityPath := filepath.Join(privateDir, "store.json")
	if _, e := os.Lstat(identityPath); os.IsNotExist(e) && create {
		entries, e := os.ReadDir(instances)
		if e != nil || len(entries) != 0 {
			return nil, errAttachmentBinding
		}
		identity.Version = 1
		identity.StoreID = uuid.NewString()
		data, _ := json.Marshal(identity)
		f, e := os.OpenFile(identityPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, errAttachmentBinding
		}
		_, we := f.Write(data)
		se := f.Sync()
		ce := f.Close()
		if we != nil || se != nil || ce != nil {
			return nil, errAttachmentBinding
		}
		if e = syncAttachmentDirectory(privateDir); e != nil {
			return nil, e
		}
	}
	if e := boundedAttachmentJSON(privateDir, "store.json", &identity); e != nil || identity.Version != 1 || !canonicalAttachmentUUID(identity.StoreID) {
		return nil, errAttachmentBinding
	}
	return &attachmentBindings{bytesDir: bytesDir, privateDir: privateDir, instancesDir: instances, id: identity.StoreID, admission: make(chan struct{}, 1), readers: make(chan struct{}, 4), syncDirectory: syncAttachmentDirectory, syncFile: func(f *os.File) error { return f.Sync() }, newID: uuid.NewString}, nil
}
func (h *Hub) attachmentBindingStore(create bool) (*attachmentBindings, error) {
	h.attachmentBindingsMu.Lock()
	defer h.attachmentBindingsMu.Unlock()
	if h.attachmentBindings != nil {
		return h.attachmentBindings, nil
	}
	home, homeErr := os.UserHomeDir()
	if homeErr != nil || !filepath.IsAbs(home) {
		return nil, errAttachmentBinding
	}
	public := AttachmentsDir()
	if public != filepath.Join(home, ".repowire", "attachments") {
		return nil, errAttachmentBinding
	}
	parent := filepath.Dir(public)
	if create {
		if e := os.MkdirAll(parent, 0700); e != nil {
			return nil, errAttachmentBinding
		}
		if e := os.Mkdir(public, 0755); e != nil && !os.IsExist(e) {
			return nil, errAttachmentBinding
		}
	}
	if info, e := os.Lstat(public); e == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return nil, errAttachmentBinding
	}
	s, e := newAttachmentBindings(public, filepath.Join(parent, "attachment-bindings-v1"), create)
	if e == nil && s != nil {
		h.attachmentBindings = s
	}
	return s, e
}
func (h *Hub) localAttachmentStoreID() string {
	s, e := h.attachmentBindingStore(false)
	if e != nil || s == nil {
		return ""
	}
	return s.id
}
func (s *attachmentBindings) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.admission <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *attachmentBindings) release() { <-s.admission }
func attachmentExportName(name string) string {
	if !utf8.ValidString(name) {
		return "attachment.bin"
	}
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || name == "" || name == "." || name == ".." {
		return "attachment.bin"
	}
	if len(name) > 256 {
		end := 256
		for !utf8.RuneStart(name[end]) {
			end--
		}
		name = name[:end]
	}
	return name
}
func attachmentExtension(name string) string {
	ext := filepath.Ext(name)
	if len(ext) < 2 || len(ext) > 12 {
		return ".bin"
	}
	for _, c := range ext[1:] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return ".bin"
		}
	}
	return ext
}

func removeOwnedAttachment(path string, expected os.FileInfo) {
	if expected == nil {
		return
	}
	if current, err := os.Lstat(path); err == nil && current.Mode().IsRegular() && os.SameFile(expected, current) {
		_ = os.Remove(path)
	}
}

// publish is called under the owner admission, after bounded multipart parsing.
func (s *attachmentBindings) publish(ctx context.Context, body io.Reader, filename, contentType string) (attachmentBindingRecord, error) {
	var empty attachmentBindingRecord
	entries, e := os.ReadDir(s.instancesDir)
	if e != nil {
		return empty, errAttachmentBinding
	}
	if len(entries) >= maxAttachmentBindingRecords {
		return empty, errAttachmentCapacity
	}
	used := attachmentDirSize(s.bytesDir)
	if used >= maxAttachmentDirSize {
		return empty, errAttachmentCapacity
	}
	filename = attachmentExportName(filename)
	if !utf8.ValidString(contentType) || len(contentType) > 128 {
		contentType = "application/octet-stream"
	}
	var f *os.File
	var id, name string
	for attempt := 0; attempt < 4; attempt++ {
		id = s.newID()
		if !canonicalAttachmentUUID(id) {
			return empty, errAttachmentBinding
		}
		name = id + attachmentExtension(filename)
		// Reserve the identity across extensions as well as the exact path:
		// legacy reads select by stem, so another extension cannot alias it.
		existing, readErr := os.ReadDir(s.bytesDir)
		if readErr != nil {
			return empty, errAttachmentBinding
		}
		collision := false
		for _, entry := range existing {
			if strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())) == id {
				collision = true
				break
			}
		}
		if _, statErr := os.Lstat(filepath.Join(s.instancesDir, id+".json")); statErr == nil {
			collision = true
		} else if !os.IsNotExist(statErr) {
			return empty, errAttachmentBinding
		}
		if collision {
			e = os.ErrExist
			continue
		}
		f, e = os.OpenFile(filepath.Join(s.bytesDir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e == nil {
			break
		}
		if !os.IsExist(e) {
			return empty, errAttachmentBinding
		}
	}
	if e != nil {
		return empty, errAttachmentBinding
	}
	createdInfo, err := f.Stat()
	if err != nil {
		f.Close()
		return empty, errAttachmentBinding
	}
	committed := false
	var recordPath string
	var recordInfo os.FileInfo
	defer func() {
		f.Close()
		if !committed {
			removeOwnedAttachment(filepath.Join(s.bytesDir, name), createdInfo)
			if recordPath != "" {
				removeOwnedAttachment(recordPath, recordInfo)
			}
		}
	}()
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, maxAttachmentFileSize+1))
	if e != nil {
		return empty, e
	}
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	if n > maxAttachmentFileSize {
		return empty, fmt.Errorf("%w: file exceeds limit", errAttachmentCapacity)
	}
	if used+n > maxAttachmentDirSize {
		return empty, errAttachmentCapacity
	}
	if e = s.syncFile(f); e != nil {
		return empty, errAttachmentBinding
	}
	if e = f.Close(); e != nil {
		return empty, errAttachmentBinding
	}
	if e = s.syncDirectory(s.bytesDir); e != nil {
		return empty, e
	}
	record := attachmentBindingRecord{attachmentBindingDescriptor: attachmentBindingDescriptor{1, s.id, id}, Basename: name, Size: n, SHA256: hex.EncodeToString(hash.Sum(nil)), Filename: filename, ContentType: contentType, UploadedAt: time.Now().UTC()}
	data, e := json.Marshal(record)
	if e != nil || len(data) > maxAttachmentBindingRecord {
		return empty, errAttachmentBinding
	}
	temp, e := os.CreateTemp(s.instancesDir, ".tmp-")
	if e != nil {
		return empty, errAttachmentBinding
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	_, we := temp.Write(data)
	recordInfo, _ = temp.Stat()
	se := s.syncFile(temp)
	ce := temp.Close()
	if we != nil || se != nil || ce != nil {
		return empty, errAttachmentBinding
	}
	final := filepath.Join(s.instancesDir, id+".json")
	if e = os.Link(tempName, final); e != nil {
		return empty, errAttachmentBinding
	}
	recordPath = final
	if e = os.Remove(tempName); e != nil {
		return empty, errAttachmentBinding
	}
	if e = s.syncDirectory(s.instancesDir); e != nil {
		return empty, e
	}
	committed = true
	return record, nil
}

// record is this store's record of an instance id, checked, without its
// bytes.
func (s *attachmentBindings) record(id string) (attachmentBindingRecord, error) {
	var r attachmentBindingRecord
	if !canonicalAttachmentUUID(id) || boundedAttachmentJSON(s.instancesDir, id+".json", &r) != nil {
		return r, errAttachmentBinding
	}
	if r.Version != 1 || r.StoreID != s.id || r.InstanceID != id || r.Basename != id+attachmentExtension(r.Basename) || r.Size < 0 || r.Size > maxAttachmentFileSize || len(r.SHA256) != 64 {
		return r, errAttachmentBinding
	}
	return r, nil
}
func (s *attachmentBindings) verifiedBytes(id string) ([]byte, attachmentBindingRecord, error) {
	r, err := s.record(id)
	if err != nil {
		return nil, r, err
	}
	f, e := openOwnedAttachment(s.bytesDir, r.Basename, false)
	if e != nil {
		return nil, r, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, maxAttachmentFileSize+1))
	sum := sha256.Sum256(b)
	if e != nil || int64(len(b)) != r.Size || hex.EncodeToString(sum[:]) != r.SHA256 {
		return nil, r, errAttachmentBinding
	}
	return b, r, nil
}
func (s *attachmentBindings) cleanupBindings(cutoff time.Time) error {
	entries, e := os.ReadDir(s.instancesDir)
	if e != nil {
		return errAttachmentBinding
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") && !cutoff.IsZero() {
			if f, err := openOwnedAttachment(s.instancesDir, entry.Name(), true); err == nil {
				info, e := f.Stat()
				f.Close()
				if e == nil && info.ModTime().Before(cutoff) {
					if e = os.Remove(filepath.Join(s.instancesDir, entry.Name())); e != nil {
						return errAttachmentBinding
					}
				}
			}
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		if !canonicalAttachmentUUID(id) {
			continue
		}
		var r attachmentBindingRecord
		if boundedAttachmentJSON(s.instancesDir, entry.Name(), &r) != nil || r.StoreID != s.id || r.InstanceID != id || filepath.Base(r.Basename) != r.Basename {
			continue
		}
		if _, e = os.Lstat(filepath.Join(s.bytesDir, r.Basename)); os.IsNotExist(e) {
			if e = os.Remove(filepath.Join(s.instancesDir, entry.Name())); e != nil {
				return errAttachmentBinding
			}
		}
	}
	return s.syncDirectory(s.instancesDir)
}
