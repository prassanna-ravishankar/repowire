package relayserver

import (
	"html"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// A paired device's key never grants MCP access: not as the relay secret,
// and not as the dashboard cookie a device signed in with. The owner's own
// key, in the same browser, still does.
func TestConsentRefusesADeviceKey(t *testing.T) {
	f := newAuthFixture(t, func(s *Server) { // pairing needs the state DB
		if err := s.EnableShareStore(filepath.Join(t.TempDir(), "state.db")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.tokens.db.Close() })
	})
	phone, _ := pairDevice(t, f.http.URL, f.key, "phone")

	for _, c := range []struct{ name, secret, cookie string }{
		{"as the relay secret", phone, ""},
		{"as the dashboard cookie", "", "rw_token=" + phone},
		{"as the secret, over the owner's cookie", phone, "rw_token=" + f.key},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := f.consent(t, "agents:read agents:write", c.secret, c.cookie)
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != 403 || res.Header.Get("Location") != "" {
				t.Fatalf("consent = %d, Location %q", res.StatusCode, res.Header.Get("Location"))
			}
			if !strings.Contains(html.UnescapeString(string(body)), errConsentDeviceKey) {
				t.Fatalf("consent page does not say why: %s", body)
			}
		})
	}

	// The owner's key in a device-signed browser still grants.
	res := f.consent(t, "agents:read", f.key, "rw_token="+phone)
	res.Body.Close()
	if res.StatusCode != 303 {
		t.Fatalf("owner's consent = %d", res.StatusCode)
	}
}
