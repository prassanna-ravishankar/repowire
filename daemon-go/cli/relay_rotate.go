package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"gopkg.in/yaml.v3"
)

// rotateKeyUsage is advanced relay rotate-key's synopsis.
const rotateKeyUsage = "advanced relay rotate-key [--overlap DURATION] [--keep-shares] [--revoke-devices] [--out-file PATH] | --end-overlap"

// maxOverlap is the longest --overlap, the relay's own cap.
const maxOverlap = 24 * time.Hour

// fallbackOverlap is how long the old key lasts when a plain rotation cannot
// revoke it at once (the daemon did not take the new key, or the revoke
// failed): the relay ends it then even if no one runs --end-overlap.
const fallbackOverlap = time.Hour

// relayRotateClient calls the relay's key routes.
var relayRotateClient = &http.Client{Timeout: 20 * time.Second}

// runRotateKey rotates this machine's relay key (credential plan 3, step 2).
// The relay mints a successor under the same tenant, and the old key is
// revoked once the successor is saved and the daemon holds it: rotate is
// rotate. --overlap keeps the old key working beside the new one, up to 24h,
// for moving several machines; --end-overlap ends that early. The tenant's
// shares and OAuth grants are revoked unless --keep-shares. The new key goes
// to config.yaml, and with --out-file to a new 0600 file, and is never
// printed: only its last four characters. --now, the old opt-in for an
// immediate revoke, is now the default and stays as a hidden alias for one
// release.
func runRotateKey(argv []string) int {
	a := parse(argv, "now", "keep-shares", "end-overlap", "revoke-devices")
	if len(a.pos) > 0 {
		return usage(rotateKeyUsage)
	}
	keepShares, outFile, overlapFlag, revokeDevices := a.bool("keep-shares"), a.string("out-file", ""), a.string("overlap", ""), a.bool("revoke-devices")
	if a.bool("end-overlap") {
		if a.bool("now") || keepShares || outFile != "" || overlapFlag != "" || revokeDevices {
			return usage(rotateKeyUsage)
		}
		return runEndOverlap()
	}
	var overlap time.Duration
	if overlapFlag != "" {
		if a.bool("now") {
			return usage(rotateKeyUsage)
		}
		d, err := time.ParseDuration(overlapFlag)
		if err != nil || d < time.Second || d > maxOverlap {
			return fatal(fmt.Errorf("--overlap %q: give a duration from 1s to 24h, such as 2h or 30m", overlapFlag))
		}
		overlap = d.Truncate(time.Second)
	}
	if a.bool("now") {
		fmt.Fprintln(os.Stderr, "repowire: --now is the default now; it will be removed in a later release.")
	}
	revokeNow := overlap == 0
	cfg, err := config.Load()
	if err != nil {
		return fatal(err)
	}
	if !cfg.Relay.Enabled || cfg.Relay.APIKey == "" {
		return fatal(errors.New("the relay is not set up on this machine (repowire setup --relay)"))
	}
	path := config.Path()
	data, err := readConfigMap(path)
	if err != nil {
		return fatal(err)
	}
	if saved, _ := mapChild(data, "relay")["api_key"].(string); saved != cfg.Relay.APIKey {
		return fatal(errors.New("the relay key in use comes from the environment (REPOWIRE_RELAY__API_KEY or REPOWIRE_API_KEY), not config.yaml; rotate it where it is set"))
	}
	// Everything that can be checked before the relay mints a key is: once
	// it has, the old key is on its way out and the new one must be saved.
	if err := writableDir(filepath.Dir(path)); err != nil {
		return fatal(fmt.Errorf("config.yaml cannot be saved: %w", err))
	}
	var out *os.File
	if outFile != "" {
		if out, err = os.OpenFile(outFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return fatal(fmt.Errorf("--out-file: %w", err))
		}
		defer out.Close()
	}
	base := relayHTTPBase(cfg.Relay.URL)
	var rotated struct {
		APIKey          string `json:"api_key"`
		PreviousExpires string `json:"previous_expires_at"`
		SharesRevoked   int    `json:"shares_revoked"`
		GrantsRevoked   int    `json:"grants_revoked"`
		RevokeError     string `json:"revoke_error"`
		// Paired devices (#1143): those that still work, and how many were
		// revoked. A relay from before pairing sends neither.
		Devices           []pairedDevice `json:"devices"`
		DevicesRevoked    int            `json:"devices_revoked"`
		DeviceRevokeError string         `json:"device_revoke_error"`
	}
	asked := overlap
	if revokeNow {
		asked = fallbackOverlap
	}
	body := map[string]any{"keep_shares": keepShares, "overlap_seconds": int64(asked / time.Second), "revoke_devices": revokeDevices}
	if err := relayKeyCall(base, "/api/v1/keys/rotate", cfg.Relay.APIKey, body, &rotated); err != nil || rotated.APIKey == "" {
		if out != nil {
			_ = os.Remove(outFile)
		}
		if err == nil {
			err = errors.New("the relay answered without a key")
		}
		return fatal(fmt.Errorf("rotate: %w; nothing changed", err))
	}
	key := rotated.APIKey
	saved := []string{}
	if out != nil {
		if _, err := out.WriteString(key + "\n"); err == nil && out.Sync() == nil {
			saved = append(saved, outFile)
		} else {
			fmt.Fprintf(os.Stderr, "repowire: --out-file: %v\n", err)
		}
	}
	mapChild(data, "relay")["api_key"] = key
	if err := writeConfigMap(path, data); err != nil {
		if len(saved) == 0 {
			// The one disaster path: the relay holds a successor no file
			// does, and the old key ends. Losing it loses the tenant.
			fmt.Fprintf(os.Stderr, "repowire: could not save the new relay key (%v). It is printed once, below: put it in relay.api_key now.\n%s\n", err, key)
			return 1
		}
		fmt.Fprintf(os.Stderr, "repowire: config.yaml: %v; the new key is only in %s: put it in relay.api_key\n", err, outFile)
	} else {
		saved = append([]string{path}, saved...)
	}
	fmt.Printf("Rotated the relay key: the new one ends in %s, saved to %s.\n", lastFour(key), strings.Join(saved, " and "))
	failed := false
	switch {
	case keepShares:
		fmt.Println("Shares and OAuth grants were kept.")
	case rotated.RevokeError != "":
		failed = true
		fmt.Printf("Shares and OAuth grants were NOT all revoked (%s). Run rotate-key again to revoke them.\n", rotated.RevokeError)
	default:
		fmt.Printf("Revoked %d share link(s) and %d OAuth grant(s).\n", rotated.SharesRevoked, rotated.GrantsRevoked)
		if rotated.GrantsRevoked > 0 {
			fmt.Println("Remote MCP clients will ask for consent again.")
		}
	}
	if printRotatedDevices(revokeDevices, rotated.Devices, rotated.DevicesRevoked, rotated.DeviceRevokeError) {
		failed = true
	}
	// The daemon must hold the new key before --now revokes the old one, or
	// this machine is cut off until a restart. A daemon that is not running
	// starts with the new key.
	reloaded, running := true, false
	c, err := newClient()
	if err == nil {
		_, err := c.request(http.MethodPost, "/relay/reload-key", map[string]any{})
		var refused *daemonError
		switch {
		case err == nil:
			running = true
			fmt.Println("The daemon reconnected with the new key.")
		case errors.As(err, &refused):
			running, reloaded = true, false
			fmt.Printf("The daemon did not take the new key (%v); restart it: repowire daemon restart\n", err)
		default:
			fmt.Println("The daemon is not running; it will use the new key when it starts.")
		}
	}
	if running {
		printPushDevices(c)
	} else {
		fmt.Println("Push devices could not be listed: check the daemon's GET /push/devices once it runs.")
	}
	switch {
	case revokeNow && reloaded:
		var revoked struct {
			Revoked int `json:"revoked"`
		}
		if err := relayKeyCall(base, "/api/v1/keys/revoke-previous", key, nil, &revoked); err != nil {
			fmt.Printf("The old key was NOT revoked (%v); it works until %s. End it now: repowire advanced relay rotate-key --end-overlap\n", err, rotated.PreviousExpires)
			return 1
		}
		fmt.Println("The old key is revoked.")
	case revokeNow:
		// The daemon still holds the old key: revoking it now would cut this
		// machine off until a restart.
		fmt.Printf("The old key was NOT revoked, because the daemon did not take the new one; it works until %s. Restart the daemon, then end it: repowire advanced relay rotate-key --end-overlap\n", rotated.PreviousExpires)
		return 1
	default:
		fmt.Printf("The old key works until %s. End it sooner once every machine has the new key: repowire advanced relay rotate-key --end-overlap\n", rotated.PreviousExpires)
		if ends, err := time.Parse(time.RFC3339, rotated.PreviousExpires); err == nil && time.Until(ends) > overlap+time.Minute {
			fmt.Println("This relay does not take --overlap yet, so it kept its own 24h overlap.")
		}
	}
	fmt.Println("Give the new key to every other machine on this relay key (relay.api_key, then repowire daemon restart), an iOS app set up by pasting the key (Settings, Disconnect, paste; a paired app keeps its own key) and the dashboard (sign in again).")
	if failed {
		return 1
	}
	return 0
}

// runEndOverlap ends the overlap of an earlier rotate-key --overlap: the
// relay revokes every key of this tenant still working beside the key in
// config.yaml, which must be the new one.
func runEndOverlap() int {
	cfg, err := config.Load()
	if err != nil {
		return fatal(err)
	}
	if !cfg.Relay.Enabled || cfg.Relay.APIKey == "" {
		return fatal(errors.New("the relay is not set up on this machine (repowire setup --relay)"))
	}
	var revoked struct {
		Revoked int `json:"revoked"`
	}
	if err := relayKeyCall(relayHTTPBase(cfg.Relay.URL), "/api/v1/keys/revoke-previous", cfg.Relay.APIKey, nil, &revoked); err != nil {
		return fatal(fmt.Errorf("end overlap: %w", err))
	}
	if revoked.Revoked == 0 {
		fmt.Println("No old key was still working: there was no overlap to end.")
		return 0
	}
	fmt.Printf("Revoked %d old key(s); only the key ending in %s works now.\n", revoked.Revoked, lastFour(cfg.Relay.APIKey))
	return 0
}

// printRotatedDevices says what a rotation did to the paired devices
// (#1143): each keeps its own key unless --revoke-devices, so the owner sees
// which ones still work. It reports whether a revocation failed.
func printRotatedDevices(asked bool, devices []pairedDevice, revoked int, revokeErr string) bool {
	if asked {
		fmt.Printf("Revoked %d paired device(s).\n", revoked)
	}
	if revokeErr != "" {
		fmt.Printf("Paired devices were NOT all revoked (%s).\n", revokeErr)
	}
	if len(devices) == 0 {
		return revokeErr != ""
	}
	fmt.Printf("%d paired device(s) keep working with their own keys:\n", len(devices))
	for _, d := range devices {
		fmt.Printf("  %s (%s, paired %s)\n", d.Label, d.KeyID, d.CreatedAt)
	}
	fmt.Println("Revoke one with `repowire advanced relay devices revoke KEY_ID`, or all of them with rotate-key --revoke-devices.")
	return revokeErr != ""
}

// printPushDevices lists the phones registered for push on this daemon.
// They belong to the relay account, not the key, so a rotation keeps them:
// a phone registered with a leaked key keeps getting notifications until it
// is removed. Nothing is removed here; the list is for the user to check.
func printPushDevices(c *client) {
	out, err := c.request(http.MethodGet, "/push/devices", nil)
	if err != nil {
		fmt.Printf("Push devices could not be listed (%v): check the daemon's GET /push/devices.\n", err)
		return
	}
	devices, _ := out["devices"].([]any)
	if len(devices) == 0 {
		fmt.Println("No phones are registered for push on this daemon.")
		return
	}
	fmt.Printf("%d phone(s) registered for push on this daemon keep getting notifications after a rotation. Remove one you don't recognise with DELETE /push/devices/{token}:\n", len(devices))
	for _, raw := range devices {
		device, _ := raw.(map[string]any)
		name, _ := device["name"].(string)
		if name == "" {
			name = "(no name)"
		}
		env, _ := device["environment"].(string)
		at, _ := device["registered_at"].(string)
		token, _ := device["token"].(string)
		fmt.Printf("  %s (%s), last registered %s, token %s\n", name, env, at, token)
	}
}

// relayHTTPBase is the relay's HTTP base for its ws(s) URL.
func relayHTTPBase(raw string) string {
	base := strings.Replace(raw, "wss://", "https://", 1)
	base = strings.Replace(base, "ws://", "http://", 1)
	return strings.TrimRight(base, "/")
}

// relayKeyCall posts body to a relay key route with key in a header and
// decodes the answer into out.
func relayKeyCall(base, path, key string, body, out any) error {
	return relayRequest(context.Background(), http.MethodPost, base, path, key, body, out)
}

// relayRequest sends body to a relay route with key in a header and decodes
// the answer into out. The relay's error text is returned, never the key.
func relayRequest(ctx context.Context, method, base, path, key string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	// Named, as the update check is: the relay's edge turns some generic
	// client names away before the relay sees them (Cloudflare 1010).
	req.Header.Set("User-Agent", "repowire/"+Version)
	resp, err := relayRotateClient.Do(req)
	if err != nil {
		return fmt.Errorf("relay unreachable: %s", strings.ReplaceAll(err.Error(), key, "REDACTED"))
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		var detail struct {
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(answer, &detail)
		if detail.Detail == "" {
			detail.Detail = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("relay answered %d: %s", resp.StatusCode, detail.Detail)
	}
	return json.Unmarshal(answer, out)
}

func lastFour(key string) string {
	if len(key) <= 4 {
		return key
	}
	return key[len(key)-4:]
}

func readConfigMap(path string) (map[string]any, error) {
	data := map[string]any{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return data, nil
}

// writeConfigMap replaces path with data in one rename, mode 0600: a crash
// leaves the old file or the new one, never half of either.
func writeConfigMap(path string, data map[string]any) error {
	raw, err := yaml.Marshal(data)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// writableDir reports whether a file can be created in dir.
func writableDir(dir string) error {
	tmp, err := os.CreateTemp(dir, ".rotate-check-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	tmp.Close()
	return os.Remove(name)
}
