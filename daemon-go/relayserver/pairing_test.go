package relayserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pairCall sends method path with key (none when "") and body, and decodes
// the answer.
func pairCall(t *testing.T, base, method, path, key string, body any) (int, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, base+path, reader)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// pairDevice runs the whole flow for owner and returns the device's key and
// key id.
func pairDevice(t *testing.T, base, owner, name string) (string, string) {
	t.Helper()
	code, pair := pairCall(t, base, "POST", "/api/v1/pair", owner, nil)
	if code != 200 || pair["code"] == nil {
		t.Fatalf("pair = %d %v", code, pair)
	}
	code, claim := pairCall(t, base, "POST", "/api/v1/pair/claim", "", map[string]any{"code": pair["code"], "device_name": name})
	if code != 200 {
		t.Fatalf("claim = %d %v", code, claim)
	}
	if code, out := pairCall(t, base, "POST", "/api/v1/pair/"+pair["pair_id"].(string)+"/approve", owner, map[string]any{"approve": true}); code != 200 || out["state"] != pairApproved {
		t.Fatalf("approve = %d %v", code, out)
	}
	code, got := pairCall(t, base, "POST", "/api/v1/pair/collect", "", map[string]any{"claim_secret": claim["claim_secret"]})
	key, _ := got["api_key"].(string)
	if code != 200 || key == "" {
		t.Fatalf("collect = %d %v", code, got)
	}
	return key, got["key_id"].(string)
}

// The whole flow: the code alone gets nothing, the owner sees who claimed
// it (the wait wakes on the claim), and only after the owner approves does
// the device collect a key, once, under the owner's tenant.
func TestPairingNeedsTheOwnersApproval(t *testing.T) {
	server, s := rotationRelay(t, time.Hour)
	owner := "rw_pairing-owner-key-one"
	code, pair := pairCall(t, server.URL, "POST", "/api/v1/pair", owner, nil)
	typed, _ := pair["code"].(string)
	if code != 200 || len(typed) != 11 || typed[5] != '-' || pair["state"] != pairOpen {
		t.Fatalf("pair = %d %v", code, pair)
	}
	id := pair["pair_id"].(string)

	// The owner's wait wakes when a device claims the code.
	woke := make(chan map[string]any, 1)
	go func() {
		_, out := pairCall(t, server.URL, "GET", "/api/v1/pair/"+id+"?state=open&wait=10", owner, nil)
		woke <- out
	}()
	time.Sleep(100 * time.Millisecond)
	// Typed loosely: lower case, no dash, an O for a zero.
	loose := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(typed, "-", ""), "0", "O"))
	code, claim := pairCall(t, server.URL, "POST", "/api/v1/pair/claim", "", map[string]any{"code": loose, "device_name": "Prass's iPhone"})
	secret, _ := claim["claim_secret"].(string)
	if code != 200 || secret == "" || claim["api_key"] != nil {
		t.Fatalf("claim = %d %v", code, claim)
	}
	select {
	case out := <-woke:
		if out["state"] != pairClaimed || out["device_name"] != "Prass's iPhone" || out["claim_ip"] == "" || out["same_network"] != true {
			t.Fatalf("the owner saw %v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the owner's wait did not wake on the claim")
	}
	// Before approval the device gets nothing.
	if code, out := pairCall(t, server.URL, "POST", "/api/v1/pair/collect", "", map[string]any{"claim_secret": secret}); code != 200 || out["state"] != pairClaimed || out["api_key"] != nil {
		t.Fatalf("collect before approval = %d %v", code, out)
	}
	// The device's wait wakes on approval and collects its key.
	collected := make(chan map[string]any, 1)
	go func() {
		_, out := pairCall(t, server.URL, "POST", "/api/v1/pair/collect", "", map[string]any{"claim_secret": secret, "wait": 10})
		collected <- out
	}()
	time.Sleep(100 * time.Millisecond)
	if code, out := pairCall(t, server.URL, "POST", "/api/v1/pair/"+id+"/approve", owner, map[string]any{"approve": true}); code != 200 || out["state"] != pairApproved {
		t.Fatalf("approve = %d %v", code, out)
	}
	var got map[string]any
	select {
	case got = <-collected:
	case <-time.After(5 * time.Second):
		t.Fatal("the device's wait did not wake on approval")
	}
	device, _ := got["api_key"].(string)
	if got["state"] != pairCollected || device == "" || device == owner {
		t.Fatalf("collect = %v", got)
	}
	ownerKey, _ := s.tokens.validate(owner)
	deviceKey, ok := s.tokens.validate(device)
	if !ok || !deviceKey.device() || deviceKey.UserID != ownerKey.UserID {
		t.Fatalf("device key = %+v, want a device of %s", deviceKey, ownerKey.UserID)
	}
	if got := daemonsStatus(t, server.URL, device); got != http.StatusOK {
		t.Fatalf("the device as a client = %d", got)
	}
	// Single use: the key goes out once, and the code is spent.
	if code, out := pairCall(t, server.URL, "POST", "/api/v1/pair/collect", "", map[string]any{"claim_secret": secret}); code != http.StatusGone || out["api_key"] != nil {
		t.Fatalf("a second collect = %d %v", code, out)
	}
	if code, _ := pairCall(t, server.URL, "POST", "/api/v1/pair/claim", "", map[string]any{"code": typed}); code != http.StatusNotFound {
		t.Fatalf("a second claim = %d, want 404", code)
	}
	code, list := pairCall(t, server.URL, "GET", "/api/v1/devices", owner, nil)
	devices, _ := list["devices"].([]any)
	if code != 200 || len(devices) != 1 || devices[0].(map[string]any)["label"] != "Prass's iPhone" {
		t.Fatalf("devices = %d %v", code, list)
	}
}

// A denied claim, a code issued again, another owner, and the end of the
// pairing's life all leave the device with nothing.
func TestPairingEndsWithoutAKey(t *testing.T) {
	server, _ := rotationRelay(t, time.Hour)
	owner, other := "rw_pairing-owner-key-two", "rw_pairing-someone-else"
	claim := func(code any) (int, string) {
		status, out := pairCall(t, server.URL, "POST", "/api/v1/pair/claim", "", map[string]any{"code": code, "device_name": "phone"})
		secret, _ := out["claim_secret"].(string)
		return status, secret
	}
	collect := func(secret string) (int, any) {
		status, out := pairCall(t, server.URL, "POST", "/api/v1/pair/collect", "", map[string]any{"claim_secret": secret})
		if out["api_key"] != nil {
			t.Fatalf("a key went out: %v", out)
		}
		return status, out["state"]
	}

	// Denied.
	_, pair := pairCall(t, server.URL, "POST", "/api/v1/pair", owner, nil)
	_, secret := claim(pair["code"])
	id := pair["pair_id"].(string)
	// Another owner cannot see or answer it.
	if code, _ := pairCall(t, server.URL, "POST", "/api/v1/pair/"+id+"/approve", other, map[string]any{"approve": true}); code != http.StatusNotFound {
		t.Fatalf("another owner's approve = %d", code)
	}
	if code, _ := pairCall(t, server.URL, "GET", "/api/v1/pair/"+id, other, nil); code != http.StatusNotFound {
		t.Fatalf("another owner's read = %d", code)
	}
	pairCall(t, server.URL, "POST", "/api/v1/pair/"+id+"/approve", owner, map[string]any{"approve": false})
	if status, state := collect(secret); status != http.StatusGone || state != pairDenied {
		t.Fatalf("collect after a denial = %d %v", status, state)
	}
	if code, _ := pairCall(t, server.URL, "POST", "/api/v1/pair/"+id+"/approve", owner, map[string]any{"approve": true}); code != http.StatusGone {
		t.Fatalf("approving a denied pairing = %d, want 410", code)
	}

	// A newer code cancels the open one.
	_, first := pairCall(t, server.URL, "POST", "/api/v1/pair", owner, nil)
	pairCall(t, server.URL, "POST", "/api/v1/pair", owner, nil)
	if status, _ := claim(first["code"]); status != http.StatusNotFound {
		t.Fatalf("claiming a replaced code = %d, want 404", status)
	}

	// Approval is only for a claimed pairing.
	_, open := pairCall(t, server.URL, "POST", "/api/v1/pair", owner, nil)
	if code, _ := pairCall(t, server.URL, "POST", "/api/v1/pair/"+open["pair_id"].(string)+"/approve", owner, map[string]any{"approve": true}); code != http.StatusConflict {
		t.Fatalf("approving an unclaimed pairing = %d, want 409", code)
	}

	// Expiry: a code unclaimed past its life, and a claim never approved.
	was := pairTTL
	pairTTL = 300 * time.Millisecond
	t.Cleanup(func() { pairTTL = was })
	_, late := pairCall(t, server.URL, "POST", "/api/v1/pair", owner, nil)
	_, slow := pairCall(t, server.URL, "POST", "/api/v1/pair", other, nil)
	_, slowSecret := claim(slow["code"])
	time.Sleep(400 * time.Millisecond)
	if status, _ := claim(late["code"]); status != http.StatusNotFound {
		t.Fatalf("claiming an expired code = %d, want 404", status)
	}
	if code, _ := pairCall(t, server.URL, "POST", "/api/v1/pair/"+slow["pair_id"].(string)+"/approve", other, map[string]any{"approve": true}); code != http.StatusGone {
		t.Fatalf("approving an expired claim = %d, want 410", code)
	}
	if status, state := collect(slowSecret); status != http.StatusGone || state != pairExpired {
		t.Fatalf("collect after expiry = %d %v", status, state)
	}
	if status, _ := collect("pc_not-a-claim"); status != http.StatusNotFound {
		t.Fatalf("collect with no claim = %d", status)
	}
}

// Claims are limited per client: the code is what a claim guesses.
func TestPairingClaimsAreLimited(t *testing.T) {
	server, _ := rotationRelay(t, time.Hour)
	got := 0
	for i := 0; i < 12; i++ {
		code, _ := pairCall(t, server.URL, "POST", "/api/v1/pair/claim", "", map[string]any{"code": "AAAAA-AAAAA"})
		if code == http.StatusTooManyRequests {
			got = i
			break
		}
		if code != http.StatusNotFound {
			t.Fatalf("claim %d = %d", i, code)
		}
	}
	if got != 10 {
		t.Fatalf("the %dth claim was refused, want the 11th", got+1)
	}
}

// A device key is a client: it cannot connect as a daemon, rotate or end the
// owner's keys, pair another device, list devices or revoke another one.
func TestADeviceKeyIsOnlyAClient(t *testing.T) {
	server, _ := rotationRelay(t, time.Hour)
	owner := "rw_pairing-owner-key-three"
	device, _ := pairDevice(t, server.URL, owner, "phone")
	_, otherID := pairDevice(t, server.URL, owner, "tablet")
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/keys/rotate"},
		{"POST", "/api/v1/keys/revoke-previous"},
		{"POST", "/api/v1/pair"},
		{"GET", "/api/v1/devices"},
		{"DELETE", "/api/v1/devices/" + otherID},
	} {
		if code, _ := pairCall(t, server.URL, c.method, c.path, device, nil); code != http.StatusForbidden {
			t.Fatalf("%s %s with a device key = %d, want 403", c.method, c.path, code)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, strings.Replace(server.URL, "http", "ws", 1)+"/ws/relay?daemon_id=phone", nil)
	req.Header.Set("Authorization", "Bearer "+device)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.URL.Scheme = "http"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a daemon dial with a device key = %d, want 403", resp.StatusCode)
	}
}

// Revoking a device ends it at once: its key stops working, what it holds
// open is cut, and the push tokens it bound are dropped. The owner's
// binding, and the other device, stay. A device may sign itself out.
func TestRevokingADeviceCutsItOff(t *testing.T) {
	server, s := rotationRelay(t, time.Hour)
	owner := "rw_pairing-owner-key-four"
	device, id := pairDevice(t, server.URL, owner, "phone")
	other, otherID := pairDevice(t, server.URL, owner, "tablet")
	deviceKey, _ := s.tokens.validate(device)
	ownerKey, _ := s.tokens.validate(owner)

	held, release := s.keyUses.hold(context.Background(), deviceKey)
	defer release()
	_, list := pairCall(t, server.URL, "GET", "/api/v1/devices", owner, nil)
	for _, raw := range list["devices"].([]any) {
		d := raw.(map[string]any)
		if d["key_id"] == id && d["connected"] != true {
			t.Fatalf("a device with a live stream reads %v", d)
		}
	}
	phoneToken, ownerToken := strings.Repeat("a", 64), strings.Repeat("b", 64)
	nonce, _ := s.pushOwners.open(phoneToken, deviceKey.UserID, time.Now())
	if code, out := pairCall(t, server.URL, "POST", "/push/devices/verify", device, map[string]any{"token": phoneToken, "nonce": nonce}); code != 200 {
		t.Fatalf("the device's push verify = %d %v", code, out)
	}
	s.pushOwners.bind(ownerToken, ownerKey.UserID, ownerKey.hash, time.Now())

	code, out := pairCall(t, server.URL, "DELETE", "/api/v1/devices/"+id, owner, nil)
	if code != 200 || out["revoked"] != float64(1) || out["push_tokens_dropped"] != float64(1) {
		t.Fatalf("revoke = %d %v", code, out)
	}
	select {
	case <-held.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the device's stream was not cut")
	}
	if got := daemonsStatus(t, server.URL, device); got != http.StatusUnauthorized {
		t.Fatalf("a revoked device = %d, want 401", got)
	}
	if s.pushOwners.owner(phoneToken) != "" || s.pushOwners.owner(ownerToken) != ownerKey.UserID {
		t.Fatalf("push owners after revoke: phone %q owner %q", s.pushOwners.owner(phoneToken), s.pushOwners.owner(ownerToken))
	}
	if code, _ := pairCall(t, server.URL, "DELETE", "/api/v1/devices/"+id, owner, nil); code != http.StatusNotFound {
		t.Fatalf("revoking it again = %d, want 404", code)
	}
	if got := daemonsStatus(t, server.URL, other); got != http.StatusOK {
		t.Fatalf("the other device = %d", got)
	}
	// The other device signs itself out.
	if code, _ := pairCall(t, server.URL, "DELETE", "/api/v1/devices/"+otherID, other, nil); code != 200 {
		t.Fatalf("a device revoking itself = %d", code)
	}
	if got := daemonsStatus(t, server.URL, other); got != http.StatusUnauthorized {
		t.Fatalf("a signed-out device = %d, want 401", got)
	}
}

// A device survives the owner's rotation, and its revoke-previous: rotate
// lists it, and revokes it only when asked.
func TestDevicesSurviveARotation(t *testing.T) {
	server, _ := rotationRelay(t, time.Hour)
	owner := "rw_pairing-owner-key-five"
	device, id := pairDevice(t, server.URL, owner, "phone")
	status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", owner, nil)
	next, _ := out["api_key"].(string)
	devices, _ := out["devices"].([]any)
	if status != 200 || out["devices_revoked"] != float64(0) || len(devices) != 1 || devices[0].(map[string]any)["key_id"] != id {
		t.Fatalf("rotate = %d %v", status, out)
	}
	if code, _ := keyCall(t, server.URL, "/api/v1/keys/revoke-previous", next, nil); code != 200 {
		t.Fatalf("revoke-previous = %d", code)
	}
	if got := daemonsStatus(t, server.URL, device); got != http.StatusOK {
		t.Fatalf("the device after a rotation = %d, want 200", got)
	}
	status, out = keyCall(t, server.URL, "/api/v1/keys/rotate", next, map[string]any{"revoke_devices": true})
	if status != 200 || out["devices_revoked"] != float64(1) || len(out["devices"].([]any)) != 0 {
		t.Fatalf("rotate with revoke_devices = %d %v", status, out)
	}
	if got := daemonsStatus(t, server.URL, device); got != http.StatusUnauthorized {
		t.Fatalf("the device after revoke_devices = %d, want 401", got)
	}
}

// A paired device's key, its label and its revocation outlive the relay.
func TestDeviceKeysSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s := New("")
	if err := s.EnableShareStore(path); err != nil {
		t.Fatal(err)
	}
	s.tokens.keyLimit = newClientLimit(1000, 1000, 1000, 1000)
	ctx := context.Background()
	owner, _ := s.tokens.validate("rw_pairing-owner-key-six")
	p, code, err := s.tokens.createPairing(ctx, owner.UserID, "")
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.tokens.claimPairing(ctx, code, "phone", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.tokens.decidePairing(ctx, owner.UserID, p.ID, true); err != nil {
		t.Fatal(err)
	}
	_, kept, err := s.tokens.collectPairing(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	_, gone, _ := func() (pairing, APIKey, error) {
		p, code, _ := s.tokens.createPairing(ctx, owner.UserID, "")
		_, secret, _ := s.tokens.claimPairing(ctx, code, "tablet", "")
		_, _ = s.tokens.decidePairing(ctx, owner.UserID, p.ID, true)
		return s.tokens.collectPairing(ctx, secret)
	}()
	if _, err := s.tokens.revokeDevices(ctx, owner.UserID, s.tokens.keyID(gone.hash)); err != nil {
		t.Fatal(err)
	}
	_ = s.tokens.db.Close()

	again := New("")
	if err := again.EnableShareStore(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.tokens.db.Close() })
	key, ok := again.tokens.validate(kept.Key)
	if !ok || !key.device() || key.UserID != owner.UserID {
		t.Fatalf("the device key after a restart = %+v %v", key, ok)
	}
	if _, ok := again.tokens.validate(gone.Key); ok {
		t.Fatal("a revoked device key works after a restart")
	}
	if devices := again.deviceViews(owner.UserID); len(devices) != 1 || devices[0].Label != "phone" {
		t.Fatalf("devices after a restart = %+v", devices)
	}
}

// The owner judges a claim by where it came from, since its name is the
// claimer's: the same public IPv4 address, or the same IPv6 /64.
func TestSameNetworkIsWhereTheOwnerPairedFrom(t *testing.T) {
	for _, c := range []struct {
		owner, claim string
		want         bool
	}{
		{"203.0.113.7", "203.0.113.7", true},
		{"203.0.113.7", "203.0.113.8", false},
		{"2001:db8:1:2::1", "2001:db8:1:2:abcd::9", true},
		{"2001:db8:1:2::1", "2001:db8:1:3::1", false},
		{"203.0.113.7", "2001:db8::1", false},
		{"", "203.0.113.7", false},
	} {
		if got := sameNetwork(c.owner, c.claim); got != c.want {
			t.Errorf("sameNetwork(%q, %q) = %v, want %v", c.owner, c.claim, got, c.want)
		}
	}
}

// The owner's view of a claim compares it with where the pairing was opened.
func TestAClaimFromElsewhereReadsSo(t *testing.T) {
	_, s := rotationRelay(t, time.Hour)
	ctx := context.Background()
	for _, c := range []struct {
		claimIP string
		want    bool
	}{{"203.0.113.7", true}, {"198.51.100.9", false}} {
		p, code, err := s.tokens.createPairing(ctx, "token-owner", "203.0.113.7")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.tokens.claimPairing(ctx, code, "phone", c.claimIP); err != nil {
			t.Fatal(err)
		}
		got, _ := s.tokens.ownPairing(ctx, "token-owner", p.ID)
		if view := pairView(got); view["same_network"] != c.want || view["claim_ip"] != c.claimIP {
			t.Fatalf("a claim from %s reads %v", c.claimIP, view)
		}
	}
}
