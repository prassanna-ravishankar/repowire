package relayserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Actual relay.Client -> local net/http daemon path, not a ResponseRecorder
// standing in for the upload handler's read-deadline support. No live service.
func TestLocalBoundUploadSurvivesActualRelayHeaders(t *testing.T) {
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("HOME", root)
	home, e := os.UserHomeDir()
	if e != nil || home != root {
		t.Fatal("owned HOME proof")
	}
	t.Setenv("TMPDIR", t.TempDir())
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	startRelayDaemon(t, ctx, f, "upload-fixture")
	payload := bytes.Repeat([]byte("f"), 10*1024*1024)
	body := new(bytes.Buffer)
	mw := multipart.NewWriter(body)
	part, e := mw.CreateFormFile("file", "report.txt")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = part.Write(payload); e != nil {
		t.Fatal(e)
	}
	mw.Close()
	req, _ := http.NewRequestWithContext(ctx, "POST", f.http.URL+"/attachments", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-API-Key", f.key)
	req.Header.Set("X-Repowire-Machine", "upload-fixture")
	res, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("tunneled upload status%d", res.StatusCode)
	}
	var wire struct {
		ID      string `json:"id"`
		Binding struct {
			Version    int    `json:"version"`
			StoreID    string `json:"store_id"`
			InstanceID string `json:"instance_id"`
		} `json:"binding"`
	}
	if e = json.NewDecoder(res.Body).Decode(&wire); e != nil {
		t.Fatal(e)
	}
	download, _ := http.NewRequestWithContext(ctx, "GET", f.http.URL+"/attachments/"+wire.ID, nil)
	download.Header.Set("X-API-Key", f.key)
	download.Header.Set("X-Repowire-Machine", "upload-fixture")
	download.Header.Set("X-Repowire-Attachment-Binding-Version", "1")
	download.Header.Set("X-Repowire-Attachment-Store", wire.Binding.StoreID)
	download.Header.Set("X-Repowire-Attachment-Instance", wire.Binding.InstanceID)
	got, e := f.client.Do(download)
	if e != nil {
		t.Fatal(e)
	}
	defer got.Body.Close()
	data, e := io.ReadAll(got.Body)
	if e != nil {
		t.Fatal(e)
	}
	if got.StatusCode != 200 || got.Header.Get("X-Repowire-Attachment-Binding-Version") != "1" || got.Header.Get("X-Repowire-Attachment-Store") != wire.Binding.StoreID || got.Header.Get("X-Repowire-Attachment-Instance") != wire.ID || got.Header.Get("X-Repowire-Attachment-Size") != "10485760" || !bytes.Equal(payload, data) {
		t.Fatalf("actual tunnel status=%d version=%q storeMatches=%v instanceMatches=%v contentLength=%d bytes=%d payloadMatches=%v", got.StatusCode, got.Header.Get("X-Repowire-Attachment-Binding-Version"), got.Header.Get("X-Repowire-Attachment-Store") == wire.Binding.StoreID, got.Header.Get("X-Repowire-Attachment-Instance") == wire.ID, got.ContentLength, len(data), bytes.Equal(payload, data))
	}
}
