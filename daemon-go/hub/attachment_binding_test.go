package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/repowire/repowire/daemon-go/state"
)

func attachmentTestHome(t *testing.T) string {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("HOME", root)
	home, e := os.UserHomeDir()
	if e != nil || home != root {
		t.Fatal("owned HOME proof")
	}
	expected := filepath.Join(root, ".repowire", "attachments")
	if AttachmentsDir() != expected {
		t.Fatal("attachment containment")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	return root
}
func testBindingStore(t *testing.T) *attachmentBindings {
	t.Helper()
	root := t.TempDir()
	public := filepath.Join(root, "attachments")
	if e := os.Mkdir(public, 0700); e != nil {
		t.Fatal(e)
	}
	s, e := newAttachmentBindings(public, filepath.Join(root, "bindings"), true)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func TestBoundAttachmentPublicationAndReplacement(t *testing.T) {
	s := testBindingStore(t)
	var order []string
	s.syncDirectory = func(path string) error {
		if path == s.bytesDir {
			order = append(order, "public-dir")
		} else {
			order = append(order, "private-dir")
		}
		return syncAttachmentDirectory(path)
	}
	r, e := s.publish(context.Background(), strings.NewReader("original"), "../report.txt", "text/plain")
	if e != nil {
		t.Fatal(e)
	}
	if r.InstanceID == "" || r.Filename != "report.txt" || strings.Join(order, ",") != "public-dir,private-dir" {
		t.Fatal("publication identity/order")
	}
	b, _, e := s.verifiedBytes(r.InstanceID)
	if e != nil || string(b) != "original" {
		t.Fatal("bound bytes")
	}
	restarted, e := newAttachmentBindings(s.bytesDir, s.privateDir, false)
	if e != nil || restarted.id != s.id {
		t.Fatal("restart identity")
	}
	if e = os.WriteFile(filepath.Join(s.bytesDir, r.Basename), []byte("replaced"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.verifiedBytes(r.InstanceID); e == nil {
		t.Fatal("replaced bytes accepted")
	}
	if e = os.Remove(filepath.Join(s.bytesDir, r.Basename)); e != nil {
		t.Fatal(e)
	}
	if e = s.cleanupBindings(time.Time{}); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(s.instancesDir, r.InstanceID+".json")); !os.IsNotExist(e) {
		t.Fatal("orphan association kept")
	}
}
func TestBoundAttachmentCollisionAndFailedPublication(t *testing.T) {
	s := testBindingStore(t)
	first := uuid.NewString()
	second := uuid.NewString()
	path := filepath.Join(s.bytesDir, first+".png")
	if e := os.WriteFile(path, []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	calls := 0
	s.newID = func() string {
		calls++
		if calls == 1 {
			return first
		}
		return second
	}
	r, e := s.publish(context.Background(), strings.NewReader("new"), "x.txt", "text/plain")
	if e != nil || r.InstanceID != second {
		t.Fatal("exclusive allocation")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "keep" {
		t.Fatal("collision overwrote file")
	}
	s.syncDirectory = func(string) error { return errors.New("injected sync failure") }
	_, e = s.publish(context.Background(), strings.NewReader("bad"), "y.bin", "text/plain")
	if e == nil {
		t.Fatal("failed sync advertised success")
	}
}
func multipartAttachment(t *testing.T, contents []byte, files int) (*bytes.Buffer, string) {
	t.Helper()
	body := new(bytes.Buffer)
	w := multipart.NewWriter(body)
	for i := 0; i < files; i++ {
		p, e := w.CreateFormFile("file", "report.txt")
		if e != nil {
			t.Fatal(e)
		}
		if _, e = p.Write(contents); e != nil {
			t.Fatal(e)
		}
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	return body, w.FormDataContentType()
}
func TestBoundAttachmentRealHTTPAndLegacy(t *testing.T) {
	attachmentTestHome(t)
	h := &Hub{}
	mux := http.NewServeMux()
	h.registerAttachmentRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	body, ctype := multipartAttachment(t, []byte("report"), 1)
	resp, e := http.Post(srv.URL+"/attachments", ctype, body)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("upload status=%d", resp.StatusCode)
	}
	var got struct {
		ID      string                      `json:"id"`
		Binding attachmentBindingDescriptor `json:"binding"`
	}
	if e = json.NewDecoder(resp.Body).Decode(&got); e != nil {
		t.Fatal(e)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/attachments/"+got.ID, nil)
	req.Header.Set(bindingVersionHeader, "1")
	req.Header.Set(bindingStoreHeader, got.Binding.StoreID)
	req.Header.Set(bindingInstanceHeader, got.ID)
	res, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || string(b) != "report" || res.Header.Get(bindingInstanceHeader) != got.ID || res.Header.Get(bindingStoreHeader) != got.Binding.StoreID || res.Header.Get(bindingVersionHeader) != "1" {
		t.Fatal("positive bound read proof")
	}
	legacy, e := http.Get(srv.URL + "/attachments/" + got.ID)
	if e != nil {
		t.Fatal(e)
	}
	defer legacy.Body.Close()
	if legacy.StatusCode != 200 || legacy.Header.Get(bindingVersionHeader) != "" {
		t.Fatal("legacy GET compatibility")
	}
	req.Header.Set(bindingStoreHeader, uuid.NewString())
	bad, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer bad.Body.Close()
	if bad.StatusCode != 404 || bad.Header.Get(bindingVersionHeader) != "" {
		t.Fatal("wrong store fell through")
	}
	store := h.attachmentBindings
	if e = os.Symlink(filepath.Join(store.privateDir, "store.json"), filepath.Join(store.bytesDir, "guess.json")); e != nil {
		t.Fatal(e)
	}
	hidden, e := http.Get(srv.URL + "/attachments/guess")
	if e != nil {
		t.Fatal(e)
	}
	defer hidden.Body.Close()
	if hidden.StatusCode != 404 {
		t.Fatal("private symlink export")
	}
}
func TestBoundAttachmentMultipartCapsAndTempCleanup(t *testing.T) {
	attachmentTestHome(t)
	h := &Hub{}
	srv := httptest.NewServer(http.HandlerFunc(h.uploadAttachment))
	defer srv.Close()
	for _, tc := range []struct {
		bytes  int
		files  int
		status int
	}{{maxAttachmentFileSize + 128*1024, 1, 413}, {5, 2, 422}} {
		b, ctype := multipartAttachment(t, bytes.Repeat([]byte("x"), tc.bytes), tc.files)
		res, e := http.Post(srv.URL, ctype, b)
		if e != nil {
			t.Fatal(e)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("status %d expected%d", res.StatusCode, tc.status)
		}
		entries, e := os.ReadDir(os.TempDir())
		if e != nil || len(entries) != 0 {
			t.Fatal("multipart temp leaked")
		}
		if h.attachmentBindings != nil {
			records, _ := os.ReadDir(h.attachmentBindings.instancesDir)
			if len(records) != 0 {
				t.Fatal("rejected upload created association")
			}
		}
	}
}
func TestBoundAttachmentSlowBodyHasRealReadDeadline(t *testing.T) {
	attachmentTestHome(t)
	h := &Hub{attachmentUploadTimeout: 100 * time.Millisecond}
	srv := httptest.NewServer(http.HandlerFunc(h.uploadAttachment))
	defer srv.Close()
	read, write := io.Pipe()
	defer read.Close()
	defer write.Close()
	req, _ := http.NewRequest("POST", srv.URL, read)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=slow")
	done := make(chan *http.Response, 1)
	go func() { res, _ := http.DefaultClient.Do(req); done <- res }()
	// The body begins a real part but never finishes. No sleeps or request retry.
	if _, e := write.Write([]byte("--slow\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x\"\r\n\r\n")); e != nil {
		t.Fatal(e)
	}
	select {
	case res := <-done:
		if res == nil {
			t.Fatal("missing deadline response")
		}
		res.Body.Close()
		if res.StatusCode != 422 {
			t.Fatalf("status%d", res.StatusCode)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server upload read deadline did not stop slow body")
	}
	if e := h.attachmentBindings.acquire(context.Background()); e != nil {
		t.Fatal(e)
	}
	h.attachmentBindings.release()
}

func TestBoundAttachmentDurablePublicationFailureOrder(t *testing.T) {
	for _, failure := range []string{"public-file", "public-dir", "private-file", "private-dir", ""} {
		t.Run("fail-"+failure, func(t *testing.T) {
			s := testBindingStore(t)
			var order []string
			event := func(stage string) error {
				order = append(order, stage)
				if stage == failure {
					return errors.New("injected durable publication failure")
				}
				return nil
			}
			s.syncFile = func(f *os.File) error {
				stage := "private-file"
				if filepath.Dir(f.Name()) == s.bytesDir {
					stage = "public-file"
				}
				if e := event(stage); e != nil {
					return e
				}
				return f.Sync()
			}
			s.syncDirectory = func(p string) error {
				stage := "private-dir"
				if p == s.bytesDir {
					stage = "public-dir"
				}
				if e := event(stage); e != nil {
					return e
				}
				return syncAttachmentDirectory(p)
			}
			_, e := s.publish(context.Background(), strings.NewReader("bytes"), "report.txt", "text/plain")
			if failure != "" {
				if e == nil {
					t.Fatal("failed durable stage advertised success")
				}
				pub, _ := os.ReadDir(s.bytesDir)
				private, _ := os.ReadDir(s.instancesDir)
				if len(pub) != 0 || len(private) != 0 {
					t.Fatal("failed publication leaked owned temporary/association")
				}
			} else {
				if e != nil {
					t.Fatal(e)
				}
				if strings.Join(order, ",") != "public-file,public-dir,private-file,private-dir" {
					t.Fatal("durability order")
				}
			}
		})
	}
}
func TestBoundAttachmentConcurrentQuotaAndCancelledAdmission(t *testing.T) {
	s := testBindingStore(t)
	f, e := os.Create(filepath.Join(s.bytesDir, "capacity.bin"))
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Truncate(maxAttachmentDirSize - 3); e != nil {
		t.Fatal(e)
	}
	f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := make(chan struct{})
	result := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			if e := s.acquire(ctx); e != nil {
				result <- e
				return
			}
			defer s.release()
			_, e := s.publish(ctx, strings.NewReader("abc"), "x.txt", "text/plain")
			result <- e
		}()
	}
	close(start)
	successes, refused := 0, 0
	for i := 0; i < 2; i++ {
		select {
		case e := <-result:
			if e == nil {
				successes++
			} else if errors.Is(e, errAttachmentCapacity) {
				refused++
			} else {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatal("owned uploads did not settle")
		}
	}
	if successes != 1 || refused != 1 || attachmentDirSize(s.bytesDir) > maxAttachmentDirSize {
		t.Fatal("concurrent quota overcommitted")
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if e = s.acquire(cancelled); !errors.Is(e, context.Canceled) {
		if e == nil {
			s.release()
		}
		t.Fatal("cancelled admission accepted")
	}
	if e = s.acquire(context.Background()); e != nil {
		t.Fatal(e)
	}
	s.release()
}

func TestBoundAttachmentRetentionAndDirectProjection(t *testing.T) {
	attachmentTestHome(t)
	s := newInboxStack(t)
	mux, ok := s.srv.Config.Handler.(*http.ServeMux)
	if !ok {
		t.Fatal("fixture mux")
	}
	s.h.registerAttachmentRoutes(mux)
	peer := s.connect(t, map[string]any{"display_name": "file-recipient", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/fixture"}, nil)
	body, ctype := multipartAttachment(t, []byte("retained"), 1)
	res, e := http.Post(s.srv.URL+"/attachments", ctype, body)
	if e != nil {
		t.Fatal(e)
	}
	var uploaded map[string]any
	if e = json.NewDecoder(res.Body).Decode(&uploaded); e != nil {
		res.Body.Close()
		t.Fatal(e)
	}
	res.Body.Close()
	id, _ := uploaded["id"].(string)
	binding, ok := uploaded["binding"].(map[string]any)
	if !ok {
		t.Fatal("missing managed binding")
	}
	row := state.InboxItem{ID: "inb-bound-retention", Direction: state.InboxOut, Kind: "notify", FromPeerID: string(s.human), FromName: "human", ToPeerID: string(peer.id), ToName: "file-recipient", Text: "shared", Attachments: []map[string]any{uploaded}}
	if e = s.store.InsertInboxItem(context.Background(), &row); e != nil {
		t.Fatal(e)
	}
	page := s.conversation(t, "peer="+string(peer.id))
	items := anyList(page["items"])
	if len(items) != 1 {
		t.Fatal("source item")
	}
	evidence := items[0].(map[string]any)["attachment_evidence"].(map[string]any)
	ref := anyList(evidence["references"])[0].(map[string]any)
	candidate := ref["local_open_binding"].(map[string]any)
	if candidate["instance_id"] != id || candidate["store_id"] != binding["store_id"] || ref["storage_origin"].(map[string]any)["state"] != "unknown" {
		t.Fatal("canonical candidate contract")
	}
	now := time.Now().Add(8 * 24 * time.Hour)
	policy := state.RetentionPolicy{Content: 7 * 24 * time.Hour, Records: 180 * 24 * time.Hour}
	s.h.WithRetention(policy, s.store)
	if result := s.h.ExpireAttachments(context.Background(), policy, now); result["attachments.delete"] != 0 {
		t.Fatal("binding file expired while referenced")
	}
	if _, e = s.store.Sweep(context.Background(), policy, now); e != nil {
		t.Fatal(e)
	}
	if result := s.h.ExpireAttachments(context.Background(), policy, now); result["attachments.delete"] != 1 {
		t.Fatal("unreferenced bytes did not expire")
	}
	if _, _, e = s.h.attachmentBindings.verifiedBytes(id); e == nil {
		t.Fatal("expired file remained bound")
	}
	page = s.conversation(t, "peer="+string(peer.id))
	items = anyList(page["items"])
	if len(items) != 1 {
		t.Fatal("retained source record missing")
	}
	ev := items[0].(map[string]any)["attachment_evidence"].(map[string]any)
	if len(anyList(ev["references"])) != 0 {
		t.Fatal("expired source metadata reconstructed")
	}
}

func TestBoundAttachmentFailureCleanupDoesNotUnlinkReplacement(t *testing.T) {
	s := testBindingStore(t)
	id := uuid.NewString()
	s.newID = func() string { return id }
	path := filepath.Join(s.bytesDir, id+".txt")
	s.syncDirectory = func(dir string) error {
		if dir == s.bytesDir {
			if e := os.Rename(path, path+".original"); e != nil {
				return e
			}
			if e := os.WriteFile(path, []byte("replacement"), 0600); e != nil {
				return e
			}
			return errors.New("injected failure after replacement")
		}
		return nil
	}
	if _, e := s.publish(context.Background(), strings.NewReader("owned original"), "r.txt", "text/plain"); e == nil {
		t.Fatal("failure returned success")
	}
	b, e := os.ReadFile(path)
	if e != nil || string(b) != "replacement" {
		t.Fatal("cleanup unlinked a replacement object")
	}
}

func TestBoundAttachmentEmptyProofHeaderDoesNotFallBack(t *testing.T) {
	attachmentTestHome(t)
	h := &Hub{}
	mux := http.NewServeMux()
	h.registerAttachmentRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	body, ctype := multipartAttachment(t, []byte("bytes"), 1)
	res, e := http.Post(srv.URL+"/attachments", ctype, body)
	if e != nil {
		t.Fatal(e)
	}
	var wire struct {
		ID string `json:"id"`
	}
	json.NewDecoder(res.Body).Decode(&wire)
	res.Body.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/attachments/"+wire.ID, nil)
	req.Header[bindingVersionHeader] = []string{""}
	bad, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer bad.Body.Close()
	if bad.StatusCode != 422 || bad.Header.Get(bindingVersionHeader) != "" {
		t.Fatal("empty proof header used legacy GET")
	}
}

func TestBoundAttachmentRejectsRelativeOrMissingHome(t *testing.T) {
	t.Setenv("HOME", "relative-unowned-home")
	if _, e := (&Hub{}).attachmentBindingStore(true); e == nil {
		t.Fatal("relative storage root accepted")
	}
	t.Setenv("HOME", "")
	if _, e := (&Hub{}).attachmentBindingStore(true); e == nil {
		t.Fatal("missing HOME accepted")
	}
}

func TestBoundAttachmentLegacyRejectsSymlinkRoot(t *testing.T) {
	attachmentTestHome(t)
	dir := AttachmentsDir()
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "outside.txt"), []byte("not attachment storage"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	h := &Hub{}
	mux := http.NewServeMux()
	h.registerAttachmentRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/attachments/outside")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("symlink-root legacy GET status=%d", resp.StatusCode)
	}
}
