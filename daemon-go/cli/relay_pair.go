package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"golang.org/x/term"
	"rsc.io/qr"
)

// Pairing a phone with a one-time code (#1143). The relay issues the code;
// the phone claims it; the owner approves the claim here; the phone then
// collects a key of its own. Nothing secret is shown: the code is spent on
// its first claim and grants nothing without the approval below.

const (
	pairUsage    = "advanced relay pair"
	devicesUsage = "advanced relay devices [revoke KEY_ID]"
	// pairPoll is one long-poll; it stays under relayRotateClient's timeout.
	pairPoll = 15
)

// pairTerminal reports whether pair runs at a terminal, both ways: it shows
// a code and asks a question, so a pipe, a file or an agent's tool call
// gets neither.
var pairTerminal = func() bool {
	return term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stdin.Fd()))
}

// pairInput is where the owner's answer is read.
var pairInput = func() io.Reader { return os.Stdin }

type pairState struct {
	PairID      string `json:"pair_id"`
	Code        string `json:"code"`
	State       string `json:"state"`
	ExpiresAt   string `json:"expires_at"`
	DeviceName  string `json:"device_name"`
	ClaimIP     string `json:"claim_ip"`
	SameNetwork bool   `json:"same_network"`
	KeyID       string `json:"key_id"`
}

// relayOwner is this machine's relay and its key, from config.
func relayOwner() (base, key string, err error) {
	cfg, err := config.Load()
	if err != nil {
		return "", "", err
	}
	if !cfg.Relay.Enabled || cfg.Relay.APIKey == "" {
		return "", "", errors.New("the relay is not set up on this machine (repowire setup --relay)")
	}
	return relayHTTPBase(cfg.Relay.URL), cfg.Relay.APIKey, nil
}

// pairPayload is what the QR holds: a plain string, not a URL scheme, so a
// camera hands it to no app on its own.
func pairPayload(base, code string) string {
	return "repowire-pair:v1?relay=" + url.QueryEscape(base) + "&code=" + url.QueryEscape(code)
}

func runPair(argv []string) int {
	if len(argv) > 0 {
		return usage(pairUsage)
	}
	if !pairTerminal() {
		return fatal(errors.New("pair shows a pairing code and asks you to approve the device: run it in a terminal, not through a pipe or a file"))
	}
	base, key, err := relayOwner()
	if err != nil {
		return fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var p pairState
	if err := relayRequest(ctx, http.MethodPost, base, "/api/v1/pair", key, nil, &p); err != nil {
		return fatal(fmt.Errorf("pair: %w", err))
	}
	fmt.Println("Scan this with the Repowire app (Pair with your computer). It holds a one-time code, not your relay key.")
	printQR(os.Stdout, pairPayload(base, p.Code))
	fmt.Printf("Or type the code: %s\nIt works once and ends in 5 minutes. Waiting for your phone; Ctrl-C cancels.\n", p.Code)

	p, err = waitPair(ctx, base, key, p, "open")
	if err != nil {
		return pairStopped(base, key, p, err)
	}
	if p.State != "claimed" {
		return pairEnded(p)
	}
	printClaim(p)
	yes, err := askYes(ctx)
	if err != nil {
		return pairStopped(base, key, p, err)
	}
	if err := relayRequest(ctx, http.MethodPost, base, "/api/v1/pair/"+url.PathEscape(p.PairID)+"/approve", key, map[string]any{"approve": yes}, &p); err != nil {
		return fatal(fmt.Errorf("pair: %w", err))
	}
	if !yes {
		fmt.Println("Denied: that device got nothing, and the code is spent. Run `repowire advanced relay pair` again to pair your phone.")
		return 1
	}
	fmt.Println("Approved. Waiting for the device to collect its key...")
	if p, err = waitPair(ctx, base, key, p, "approved"); err != nil {
		return pairStopped(base, key, p, err)
	}
	if p.State != "collected" {
		return pairEnded(p)
	}
	fmt.Printf("Paired %q. It has its own key (%s); revoke it any time: repowire advanced relay devices revoke %s\n", p.DeviceName, p.KeyID, p.KeyID)
	return 0
}

// waitPair long-polls the pairing until its state is not seen.
func waitPair(ctx context.Context, base, key string, p pairState, seen string) (pairState, error) {
	for p.State == seen {
		next := p
		path := "/api/v1/pair/" + url.PathEscape(p.PairID) + "?state=" + url.QueryEscape(seen) + fmt.Sprintf("&wait=%d", pairPoll)
		if err := relayRequest(ctx, http.MethodGet, base, path, key, nil, &next); err != nil {
			return p, err
		}
		p = next
	}
	return p, nil
}

// printClaim puts where the claim came from first: the device's name is
// whatever the device said, so it is the last thing to judge it by.
func printClaim(p pairState) {
	network := "NOT the network this computer is on"
	if p.SameNetwork {
		network = "the same network as this computer"
	}
	ip := p.ClaimIP
	if ip == "" {
		ip = "an unknown address"
	}
	fmt.Printf("\nA device claimed the code:\n  from %s, %s\n  calling itself %q (a name the device chose)\n", ip, network, p.DeviceName)
	fmt.Println("If you did not just scan or type this code on your own phone, answer N.")
	fmt.Print("Pair this device? [y/N] ")
}

// askYes reads the owner's answer; only y or yes is yes. It ends with ctx.
func askYes(ctx context.Context) (bool, error) {
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(pairInput()).ReadString('\n')
		answer <- line
	}()
	select {
	case line := <-answer:
		line = strings.ToLower(strings.TrimSpace(line))
		return line == "y" || line == "yes", nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// pairStopped ends a pairing cut short here (Ctrl-C, or the relay out of
// reach): a device that claimed the code is denied, so it gets nothing.
func pairStopped(base, key string, p pairState, err error) int {
	if p.State == "claimed" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = relayRequest(ctx, http.MethodPost, base, "/api/v1/pair/"+url.PathEscape(p.PairID)+"/approve", key, map[string]any{"approve": false}, &p)
	}
	if errors.Is(err, context.Canceled) {
		fmt.Println("\nCancelled; nothing was paired.")
		return 1
	}
	return fatal(fmt.Errorf("pair: %w; nothing was paired", err))
}

func pairEnded(p pairState) int {
	switch p.State {
	case "expired":
		fmt.Println("The pairing expired; nothing was paired. Run `repowire advanced relay pair` again.")
	case "cancelled":
		fmt.Println("A newer `repowire advanced relay pair` replaced this one; nothing was paired here.")
	default:
		fmt.Printf("The pairing ended (%s); nothing was paired.\n", p.State)
	}
	return 1
}

// printQR draws payload as a QR code in text, two modules a line, black on
// white whatever the terminal's colours: a scanner may not read a code
// drawn light on dark.
func printQR(w io.Writer, payload string) {
	code, err := qr.Encode(payload, qr.M)
	if err != nil {
		fmt.Fprintf(w, "(no QR code: %v)\n", err)
		return
	}
	const quiet = 4
	for y := -quiet; y < code.Size+quiet; y += 2 {
		var line strings.Builder
		line.WriteString("\x1b[38;5;16;48;5;231m")
		for x := -quiet; x < code.Size+quiet; x++ {
			top, bottom := code.Black(x, y), code.Black(x, y+1)
			switch {
			case top && bottom:
				line.WriteString("█")
			case top:
				line.WriteString("▀")
			case bottom:
				line.WriteString("▄")
			default:
				line.WriteString(" ")
			}
		}
		line.WriteString("\x1b[0m")
		fmt.Fprintln(w, line.String())
	}
}

type pairedDevice struct {
	KeyID     string `json:"key_id"`
	Label     string `json:"label"`
	CreatedAt string `json:"created_at"`
	Connected bool   `json:"connected"`
}

// runDevices lists the phones paired with this relay account, or revokes
// one.
func runDevices(argv []string) int {
	a := parse(argv)
	base, key, err := relayOwner()
	if err != nil {
		return fatal(err)
	}
	ctx := context.Background()
	switch {
	case len(a.pos) == 0:
		var out struct {
			Devices []pairedDevice `json:"devices"`
		}
		if err := relayRequest(ctx, http.MethodGet, base, "/api/v1/devices", key, nil, &out); err != nil {
			return fatal(fmt.Errorf("devices: %w", err))
		}
		printDevices(out.Devices)
		return 0
	case len(a.pos) == 2 && a.pos[0] == "revoke":
		var out struct {
			Revoked int `json:"revoked"`
			Dropped int `json:"push_tokens_dropped"`
		}
		if err := relayRequest(ctx, http.MethodDelete, base, "/api/v1/devices/"+url.PathEscape(a.pos[1]), key, nil, &out); err != nil {
			return fatal(fmt.Errorf("revoke: %w", err))
		}
		fmt.Printf("Revoked %s: it is signed out now, and %d push token(s) it registered no longer get notifications.\n", a.pos[1], out.Dropped)
		return 0
	}
	return usage(devicesUsage)
}

func printDevices(devices []pairedDevice) {
	if len(devices) == 0 {
		fmt.Println("No paired devices. Pair one with: repowire advanced relay pair")
		return
	}
	fmt.Printf("%-18s  %-24s  %-20s  %s\n", "KEY_ID", "NAME", "PAIRED", "CONNECTED")
	for _, d := range devices {
		connected := "no"
		if d.Connected {
			connected = "yes"
		}
		fmt.Printf("%-18s  %-24s  %-20s  %s\n", d.KeyID, d.Label, d.CreatedAt, connected)
	}
}
