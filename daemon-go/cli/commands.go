package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"gopkg.in/yaml.v3"
)

var Version = "0.24.4"

func Run(argv []string) int {
	return executeRoot(argv)
}

func runStatus() int {
	fmt.Println("repowire:", Version)
	for _, name := range []string{"claude-code", "codex", "opencode", "pi"} {
		if runtimeAvailable(name) || runtimeIntegrated(name) {
			mode, hooksOnly := "", ""
			if name == "claude-code" {
				mode = map[bool]string{true: " channel=experimental", false: " channel=disabled"}[channelConfigured()]
			}
			if name == "codex" && runtimeAvailable(name) && runtimeIntegrated(name) {
				hooksOnly = codexHooksOnlyHint()
				mode = map[bool]string{true: " transport=hooks", false: " transport=app-server"}[hooksOnly != ""]
			}
			fmt.Printf("%s: runtime=%s integration=%s%s\n", name,
				map[bool]string{true: "detected", false: "missing"}[runtimeAvailable(name)],
				map[bool]string{true: "installed", false: "missing"}[runtimeIntegrated(name)], mode)
			if hooksOnly != "" {
				fmt.Printf("hooks-only: codex sessions get mail only at their turn end (%s)\n", hooksOnly)
			}
		}
	}
	if cfg, err := config.Load(); err == nil {
		mobileConfigured := map[string]bool{
			"telegram": cfg.Telegram.BotToken != "" && cfg.Telegram.ChatID != "",
			"slack":    cfg.Slack.BotToken != "" && cfg.Slack.AppToken != "" && cfg.Slack.ChannelID != "",
		}
		for _, name := range []string{"telegram", "slack"} {
			if mobileConfigured[name] || mobileServiceInstalled(name) {
				fmt.Printf("%s: configured=%t service=%s\n", name, mobileConfigured[name], map[bool]string{true: "running", false: "stopped"}[mobileServiceRunning(name)])
			}
		}
	}
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	health, err := c.request(http.MethodGet, "/health", nil)
	if err != nil {
		return fatal(err)
	}
	fmt.Printf("daemon: ok (%s)\npeers: %v\nschema: %v\n", c.base, health["peers"], health["schema_version"])
	if relay, ok := health["relay"].(map[string]any); ok {
		status := first(stringValue(relay, "state"), stringValue(relay, "status"))
		if why := stringValue(relay, "last_error"); why != "" && status == "down" {
			fmt.Printf("relay: %v (%s)\n", status, why)
		} else {
			fmt.Printf("relay: %v\n", status)
		}
	}
	if proof, ok := health["hook_proof"].(map[string]any); ok {
		if n, ok := proof["refused"]; ok {
			fmt.Printf("hook proof: %v, %v refusals since the daemon started\n", proof["mode"], n)
		} else { // a daemon from before #1200 was enforced
			fmt.Printf("hook proof: %v, %v would-be refusals since the daemon started\n", proof["mode"], proof["would_refuse"])
		}
	}
	printNoInboxPeers(c)
	if updatesEnabled() {
		if latest, err := latestVersion(); err == nil && versionGreater(latest, Version) {
			fmt.Printf("update: %s available (run repowire update)\n", latest)
		}
	}
	return 0
}

// printNoInboxPeers lists the live sessions whose mail waits for their next
// turn end, each with how to give it a native inbox. Best effort.
func printNoInboxPeers(c *client) {
	body, err := c.request(http.MethodGet, "/peers", nil)
	if err != nil {
		return
	}
	peers, _ := body["peers"].([]any)
	for _, raw := range peers {
		peer, _ := raw.(map[string]any)
		metadata, _ := peer["metadata"].(map[string]any)
		if stringValue(peer, "status") == "offline" || !service.RefusesFrames(metadata) {
			continue
		}
		fmt.Printf("hooks-only: %s gets mail only at its turn end (%s)\n", first(stringValue(peer, "display_name"), stringValue(peer, "peer_id")), service.NoInboxHint(stringValue(peer, "backend")))
	}
}

func runDoctor() int {
	code := runStatus()
	printStaleMCPSessions()
	for _, binary := range []string{"tmux", "git"} {
		if _, err := execLookPath(binary); err != nil {
			fmt.Printf("warn: %s not found\n", binary)
		}
	}
	return code
}

func updatesEnabled() bool {
	raw, err := os.ReadFile(config.Path())
	if err != nil {
		return false
	}
	var data map[string]any
	if yaml.Unmarshal(raw, &data) != nil {
		return false
	}
	updates, _ := data["updates"].(map[string]any)
	enabled, _ := updates["check_enabled"].(bool)
	return enabled
}

func latestVersion() (string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	request, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/prassanna-ravishankar/repowire/releases/latest", nil)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "repowire/"+Version)
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub returned %s", response.Status)
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return "", err
	}
	return strings.TrimPrefix(payload.TagName, "v"), nil
}

func versionGreater(candidate, current string) bool {
	left, right := strings.Split(strings.TrimPrefix(candidate, "v"), "."), strings.Split(strings.TrimPrefix(current, "v"), ".")
	for index := 0; index < 3; index++ {
		a, b := versionPart(left, index), versionPart(right, index)
		if a != b {
			return a > b
		}
	}
	return false
}

func versionPart(parts []string, index int) int {
	if index >= len(parts) {
		return 0
	}
	fields := strings.FieldsFunc(parts[index], func(r rune) bool { return r < '0' || r > '9' })
	if len(fields) == 0 {
		return 0
	}
	value, _ := strconv.Atoi(fields[0])
	return value
}

func runLink(argv []string) int {
	a := parse(argv)
	pane := a.string("pane", os.Getenv("TMUX_PANE"))
	backend := a.string("backend", "")
	if pane == "" || backend == "" {
		return usage("setup link --pane %42 --backend BACKEND [--name NAME] [--circle C]")
	}
	body := map[string]any{"backend": backend}
	copyFlags(body, a, "name", "circle", "cwd")
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	result, err := c.request(http.MethodPost, "/panes/"+url.PathEscape(pane)+"/link", body)
	if err != nil {
		return fatal(err)
	}
	printJSON(result)
	if linked, _ := result["linked"].(bool); !linked {
		return 1
	}
	return 0
}

const peerUsage = "peers <list|describe|whoami|restart|doctor|rehook|register|unregister|prune|claim-role|delivery|asks|deliveries>"

func runPeer(argv []string) int {
	if len(argv) == 0 {
		return usage(peerUsage)
	}
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	return peerCommand(c, argv)
}

// peerCommand runs one peers subcommand against c.
func peerCommand(c *client, argv []string) int {
	if len(argv) == 0 {
		return usage(peerUsage)
	}
	a := parse(argv[1:], peerBoolFlags...)
	var err error
	switch argv[0] {
	case "list":
		q := url.Values{}
		if !a.bool("show-offline") {
			q.Set("status", "online")
		}
		// Routing view: peers nobody can send work to are hidden unless asked.
		if !a.bool("include-hidden") {
			q.Set("listed", "true")
		}
		addQuery(q, "source", a.string("source", ""))
		if a.bool("all-machines") {
			q.Set("machines", "all")
		}
		result, err := c.request(http.MethodGet, pathQuery("/peers", q), nil)
		if err != nil {
			return fatal(err)
		}
		if a.bool("json") {
			printJSON(result)
			return 0
		}
		if a.bool("all-machines") {
			renderMachinePeers(os.Stdout, result)
			return 0
		}
		printPeers(result)
		return 0
	case "describe":
		if len(a.pos) < 1 {
			return usage("peers describe NAME_OR_ID [--circle C]")
		}
		q := url.Values{}
		addQuery(q, "circle", a.string("circle", ""))
		result, err := c.request(http.MethodGet, pathQuery("/peers/"+url.PathEscape(a.pos[0]), q), nil)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	case "new":
		if len(a.pos) < 1 {
			return usage("spawn PATH --backend BACKEND")
		}
		currentCircle := ownCircle()
		circle := first(a.string("circle", ""), currentCircle)
		if circle == "" {
			return usage("spawn PATH --circle CIRCLE [--backend BACKEND]")
		}
		body := map[string]any{"path": abs(a.pos[0]), "backend": a.string("backend", "claude-code"), "circle": circle}
		if pane := callerPlace().ID; pane != "" && circle == currentCircle {
			body["source_pane"] = pane
		}
		for _, key := range []string{"profile", "command", "message", "container"} {
			if value := a.string(key, ""); value != "" {
				body[key] = value
			}
		}
		// A bare or empty flag reads as "true" (the parser's bare-flag
		// value), which no agy conversation id is: refused, never adopted.
		if given := a.flags["session"]; len(given) > 0 && (given[len(given)-1] == "" || given[len(given)-1] == "true") {
			return usage("--session needs the id of the conversation to adopt")
		}
		if container, ok := body["container"].(string); ok {
			// A daemon without the choice would ignore container and spawn
			// in its default: ask it first.
			if err := daemonContainers(c, container); err != nil {
				return fatal(err)
			}
		}
		if session := a.string("session", ""); session != "" {
			// A daemon without adoption would ignore session_id and start a
			// new conversation: ask it first.
			if err := daemonAdopts(c, body["backend"].(string)); err != nil {
				return fatal(err)
			}
			body["session_id"] = session
		}
		if body["message"] != nil {
			// The opening message is sent from the spawner once the peer
			// registers; an identity that fails to resolve stops the spawn
			// rather than send it unattributed.
			from, ferr := senderForMessage(c)
			if ferr != nil {
				return fatal(ferr)
			}
			if from != "" {
				body["from_peer"] = from
			}
		}
		result, err := c.request(http.MethodPost, "/spawn", body)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	case "register":
		path := a.string("path", mustGetwd())
		circle := first(a.string("circle", ""), ownCircle())
		if circle == "" {
			return usage("peers register requires --circle CIRCLE outside tmux")
		}
		body := map[string]any{"name": a.string("name", filepath.Base(path)), "path": abs(path), "backend": a.string("backend", "claude-code"), "circle": circle}
		result, err := c.request(http.MethodPost, "/peers", body)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	case "unregister":
		if len(a.pos) < 1 {
			return usage("peers unregister NAME_OR_ID")
		}
		_, err := c.request(http.MethodDelete, "/peers/"+url.PathEscape(a.pos[0]), nil)
		if err != nil {
			return fatal(err)
		}
		fmt.Println("unregistered", a.pos[0])
		return 0
	case "restart":
		if len(a.pos) < 1 {
			return usage("peers restart NAME_OR_ID [--fresh] [--dry-run] [--no-wait] [-m MESSAGE] [--status|--cancel]")
		}
		path := "/peers/" + url.PathEscape(a.pos[0]) + "/restart"
		q := url.Values{}
		addQuery(q, "circle", a.string("circle", ""))
		var result map[string]any
		var err error
		switch {
		case a.bool("status"):
			result, err = c.request(http.MethodGet, pathQuery(path, q), nil)
		case a.bool("cancel"):
			result, err = c.request(http.MethodDelete, pathQuery(path, q), nil)
			if restart, ok := result["restart"].(map[string]any); ok {
				printJSON(result)
				return printRestartOutcome(restart)
			}
		default:
			body := map[string]any{"dry_run": a.bool("dry-run"), "fresh": a.bool("fresh"), "wait": a.string("wait", "true") != "false"}
			if value := a.string("message", ""); value != "" {
				body["message"] = value
			}
			if value := a.string("circle", ""); value != "" {
				body["circle"] = value
			}
			from, ferr := senderForMessage(c)
			if ferr != nil && body["message"] != nil && !a.bool("dry-run") {
				return fatal(ferr) // a message is never sent misattributed; a preview sends none
			}
			if ferr == nil && from != "" {
				body["from_peer"] = from
			}
			result, err = c.request(http.MethodPost, path, body)
		}
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return printRestartOutcome(result)
	case "doctor":
		if len(a.pos) < 1 {
			return usage("peers doctor NAME_OR_ID")
		}
		q := url.Values{}
		addQuery(q, "circle", a.string("circle", ""))
		result, err := c.request(http.MethodGet, pathQuery("/peers/"+url.PathEscape(a.pos[0])+"/doctor", q), nil)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		if a.bool("fix") && hasInboundContradiction(result) {
			body := map[string]any{"apply": true}
			if circle := a.string("circle", ""); circle != "" {
				body["circle"] = circle
			}
			fixed, fixErr := c.request(http.MethodPost, "/peers/"+url.PathEscape(a.pos[0])+"/rehook", body)
			if fixErr != nil {
				return fatal(fixErr)
			}
			fmt.Println("rehook repair:")
			printJSON(fixed)
		}
		return contradictionExit(result)
	case "rehook":
		if a.bool("stale") {
			result, err := c.request(http.MethodPost, "/peers/rehook", map[string]any{"apply": a.bool("apply")})
			if err != nil {
				return fatal(err)
			}
			return printStaleHooks(result)
		}
		if len(a.pos) < 1 {
			return usage("peers rehook NAME_OR_ID [--apply] | rehook --stale [--apply]")
		}
		body := map[string]any{"apply": a.bool("apply")}
		if value := a.string("circle", ""); value != "" {
			body["circle"] = value
		}
		result, err := c.request(http.MethodPost, "/peers/"+url.PathEscape(a.pos[0])+"/rehook", body)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	case "ask":
		if len(a.pos) < 2 {
			return usage("send --wait NAME QUERY")
		}
		from, err := cliPeerIdentity(c)
		if err != nil {
			return fatal(err)
		}
		body := map[string]any{"from_peer": from, "to_peer": a.pos[0], "text": strings.Join(a.pos[1:], " ")}
		if value := a.string("circle", ""); value != "" {
			body["circle"] = value
		}
		result, err := c.request(http.MethodPost, "/ask", body)
		if err != nil {
			return fatal(err)
		}
		cid := stringValue(result, "correlation_id")
		wait, err := c.request(http.MethodPost, "/asks/"+url.PathEscape(cid)+"/wait", map[string]any{"peer_id": from, "timeout_seconds": a.integer("timeout", 60)})
		if err != nil {
			return fatal(err)
		}
		fmt.Println(first(stringValue(wait, "reply"), stringValue(wait, "message"), jsonText(wait)))
		return 0
	case "prune":
		result, err := c.request(http.MethodGet, "/peers", nil)
		if err != nil {
			return fatal(err)
		}
		offline := []map[string]any{}
		for _, raw := range anySlice(result["peers"]) {
			peer, _ := raw.(map[string]any)
			if stringValue(peer, "status") == "offline" {
				offline = append(offline, peer)
			}
		}
		if len(offline) == 0 {
			fmt.Println("no offline peers to prune")
			return 0
		}
		for _, peer := range offline {
			fmt.Println("offline:", first(stringValue(peer, "display_name"), stringValue(peer, "peer_id")))
		}
		if a.bool("dry-run") {
			fmt.Printf("%d offline peer(s) would be pruned\n", len(offline))
			return 0
		}
		if !a.bool("force") {
			fmt.Fprintf(os.Stderr, "Remove %d offline peer(s)? [y/N] ", len(offline))
			answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			answer = strings.ToLower(strings.TrimSpace(answer))
			if answer != "y" && answer != "yes" {
				fmt.Println("cancelled")
				return 0
			}
		}
		removed := 0
		for _, peer := range offline {
			if _, err := c.request(http.MethodDelete, "/peers/"+url.PathEscape(stringValue(peer, "peer_id")), nil); err == nil {
				removed++
			}
		}
		fmt.Printf("pruned %d peer(s)\n", removed)
		return 0
	case "whoami":
		if a.bool("register") {
			backend := a.string("backend", "")
			if backend == "" {
				return usage("peers whoami --register --backend BACKEND")
			}
			path := abs(a.string("path", mustGetwd()))
			circle := first(a.string("circle", ""), ownCircle())
			if circle == "" {
				return usage("peers whoami --register --backend BACKEND --circle CIRCLE")
			}
			metadata := map[string]any{"repowire_cli_fallback": true}
			// A Codex thread registers itself by its thread, never by the
			// pane it may have inherited from the agent that started it:
			// claiming that pane could detach that agent (#1536). The thread
			// is the peer's runtime session, which the daemon binds durably.
			thread := os.Getenv("CODEX_THREAD_ID")
			if thread != "" && backend == "codex" {
				metadata["runtime_session_id"] = thread
			}
			body := map[string]any{"name": a.string("name", filepath.Base(path)), "path": path, "backend": backend, "circle": circle, "metadata": metadata}
			if pane := callerPlace(); pane.ID != "" && thread == "" {
				body["pane_id"] = pane.ID
				if pane.Socket != "" {
					body["tmux_socket"] = pane.Socket
				}
			}
			result, err := c.request(http.MethodPost, "/peers", body)
			if err != nil {
				return fatal(err)
			}
			printJSON(result)
			if thread != "" {
				// The thread's shells find their peer as a bridged thread's
				// do: by the certificate recorded under the thread.
				cert, _ := result["birth_certificate"].(map[string]any)
				recorded := false
				if cert != nil && backend == "codex" {
					if err := hooks.WriteRuntimeIdentity("codex", thread, map[string]any{"birth_certificate": cert, "mesh_closed": false}); err != nil {
						fmt.Fprintf(os.Stderr, "could not record this thread's peer: %v\n", err)
					} else {
						recorded = true
					}
				}
				if !recorded {
					id := stringValue(result, "peer_id")
					fmt.Fprintf(os.Stderr, "this Codex thread's shells do not find this peer by themselves: name it explicitly (--from-peer %s, --peer %s, --peer-id %s)\n", id, id, id)
				}
			}
			return 0
		}
		id := first(a.string("peer-id", ""), a.string("name", ""))
		if id == "" {
			thread, err := codexThreadPeer(c)
			if err != nil {
				return fatal(err)
			}
			id = thread
		}
		lookup := ""
		if id == "" {
			if pane := callerPlace(); pane.ID != "" {
				lookup = pane.LookupPath()
			}
		}
		if lookup == "" {
			if id == "" {
				return fatal(fmt.Errorf("no registered peer for this pane; pass --name or --register"))
			}
			lookup = "/peers/" + url.PathEscape(id)
		}
		result, err := c.request(http.MethodGet, lookup, nil)
		if err != nil {
			return fatal(err)
		}
		if id == "" {
			if err := checkThreadOwns(result, callerPlace().ID); err != nil {
				return fatal(err)
			}
		}
		printJSON(result)
		return 0
	case "asks":
		return peerPoll(c, a, "/asks/pending", "asks")
	case "deliveries":
		return peerPoll(c, a, "/deliveries/pending", "deliveries")
	case "ack":
		if len(a.pos) < 1 {
			return usage("reply CORR_ID [MESSAGE]")
		}
		from := a.string("from-peer", "")
		if from == "" {
			from, err = cliPeerIdentity(c)
			if err != nil {
				return fatal(err)
			}
		}
		body := map[string]any{"correlation_id": a.pos[0], "from_peer": from}
		if msg := a.string("message", ""); msg != "" {
			body["message"] = msg
		}
		_, err := c.request(http.MethodPost, "/ack", body)
		if err != nil {
			return fatal(err)
		}
		fmt.Println("acked #" + a.pos[0])
		return 0
	case "decline":
		if len(a.pos) < 1 || a.string("reason", "") == "" {
			return usage("reply CORR_ID REASON")
		}
		from := a.string("from-peer", "")
		if from == "" {
			from, err = cliPeerIdentity(c)
			if err != nil {
				return fatal(err)
			}
		}
		_, err := c.request(http.MethodPost, "/decline", map[string]any{"correlation_id": a.pos[0], "reason": a.string("reason", ""), "from_peer": from})
		if err != nil {
			return fatal(err)
		}
		fmt.Println("declined #" + a.pos[0])
		return 0
	case "delegate":
		return runPeerDelegate(c, a)
	case "send":
		return runPeerSend(c, a)
	case "reply":
		return runPeerReply(c, a)
	case "forward":
		return runPeerForward(c, a)
	case "wait":
		return runPeerWait(c, a)
	case "messages", "inbox":
		return runPeerMessages(c, a)
	case "read":
		return runPeerRead(c, a)
	case "delivery":
		return runPeerDelivery(c, a)
	case "claim-role":
		if len(a.pos) < 1 || a.pos[0] != "orchestrator" {
			return usage("peers claim-role orchestrator")
		}
		peerName := a.string("peer", "")
		if peerName == "" {
			peerName, err = cliPeerIdentity(c)
			if err != nil {
				return fatal(err)
			}
		}
		body := map[string]any{"peer_name": peerName, "role": "orchestrator", "force": a.bool("force")}
		if value := a.string("circle", ""); value != "" {
			body["circle"] = value
		}
		result, err := c.request(http.MethodPost, "/peers/claim-role", body)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	default:
		return usage(peerUsage)
	}
}

func peerPoll(c *client, a args, path, key string) int {
	q := url.Values{}
	for _, name := range []string{"peer-id", "pane-id", "peer", "direction"} {
		addQuery(q, strings.ReplaceAll(name, "-", "_"), a.string(name, ""))
	}
	if q.Get("peer_id") == "" && q.Get("pane_id") == "" && q.Get("peer") == "" {
		identity, err := cliPeerIdentity(c)
		if err != nil {
			return fatal(err)
		}
		q.Set("peer_id", identity)
	}
	result, err := c.request(http.MethodGet, pathQuery(path, q), nil)
	if err != nil {
		return fatal(err)
	}
	printJSON(result[key])
	return 0
}

// codexThreadPeer is the peer of the Codex thread this shell runs in, when
// the daemon knows it: a Codex App Server thread has no pane, and a pane or
// rex block it inherited may be another agent's, so the thread comes first.
// "" when the thread has no recorded peer or the daemon answers 404 for it;
// any other failure is an error, so a caller never falls back to an
// inherited place's agent while the thread's own peer may exist.
func codexThreadPeer(c *client) (string, error) {
	id := hooks.CodexThreadPeerID(os.Getenv("CODEX_THREAD_ID"))
	if id == "" {
		return "", nil
	}
	_, err := c.request(http.MethodGet, "/peers/"+url.PathEscape(id), nil)
	var de *daemonError
	if errors.As(err, &de) && de.status == http.StatusNotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("could not look up this Codex thread's peer %s: %w (name the peer explicitly: --peer for inbox and reply, --from-peer for send, --peer-id for peers whoami)", id, err)
	}
	return id, nil
}

// callerPlace is the place the CLI names its agent by, from its environment
// as a hook's place is named: $TMUX_PANE on the tmux server $TMUX names, else
// $REX_BLOCK on $REX_SERVER (#1491). A tmux pane wins: a tmux inside a rex tab
// is the innermost place, so a shell in tmux ($TMUX) that lost $TMUX_PANE
// names no place rather than the rex block outside it. A Codex thread's shell keeps to $TMUX_PANE alone:
// its identity is the thread's (codexThreadPeer), and a block it inherited
// may be another agent's; a pane's agent counts only if it is the thread
// (checkThreadOwns).
func callerPlace() proto.Pane {
	if pane := os.Getenv("TMUX_PANE"); pane != "" {
		return proto.Pane{Socket: proto.EnvTmuxSocket(), ID: pane}
	}
	if os.Getenv("TMUX") != "" {
		return proto.Pane{}
	}
	if block := os.Getenv("REX_BLOCK"); proto.IsRexBlock(block) && os.Getenv("CODEX_THREAD_ID") == "" {
		return proto.Pane{Socket: os.Getenv("REX_SERVER"), ID: block}
	}
	return proto.Pane{}
}

// senderForMessage is the sender a spawn's or restart's opening message is
// sent from: cliPeerIdentity, except that a place no agent holds (the daemon
// answers 404: a person's own pane) sends it unattributed, as before. Any
// other failure is returned, so the message is not sent under a default
// identity while the caller's own may exist.
func senderForMessage(c *client) (string, error) {
	from, err := cliPeerIdentity(c)
	var de *daemonError
	if errors.As(err, &de) && de.status == http.StatusNotFound {
		return "", nil
	}
	return from, err
}

func cliPeerIdentity(c *client) (string, error) {
	if id, err := codexThreadPeer(c); id != "" || err != nil {
		return id, err
	}
	place := callerPlace()
	pane := place.ID
	if pane == "" {
		return "repowire-cli", nil
	}
	peer, err := c.request(http.MethodGet, place.LookupPath(), nil)
	if err != nil {
		return "", fmt.Errorf("no registered peer for pane %s; run `repowire peers whoami --register --backend BACKEND`: %w", pane, err)
	}
	if err := checkThreadOwns(peer, pane); err != nil {
		return "", err
	}
	identity := first(stringValue(peer, "peer_id"), stringValue(peer, "display_name"), stringValue(peer, "name"))
	if identity == "" {
		return "", fmt.Errorf("registered peer for pane %s has no identity", pane)
	}
	return identity, nil
}

// checkThreadOwns refuses, in a Codex thread's shell, a place's agent that is
// not the thread itself: a thread can inherit a pane from the agent that
// started it, and must not read that agent's mail or answer as it (#1536).
// The agent is the thread when it is a Codex peer whose runtime session is
// $CODEX_THREAD_ID. Outside a Codex thread there is nothing to check.
func checkThreadOwns(peer map[string]any, place string) error {
	thread := os.Getenv("CODEX_THREAD_ID")
	if thread == "" || threadOwns(peer, thread) {
		return nil
	}
	agent := first(stringValue(peer, "peer_id"), stringValue(peer, "display_name"), "an agent")
	return fmt.Errorf("this shell is Codex thread %s, and %s is registered to its pane %s, not this thread; name this thread's peer explicitly (--from-peer for send, reply, forward and wait; --peer for inbox and read; --peer-id for peers whoami), or register it with `repowire peers whoami --register --backend codex`", thread, agent, place)
}

// threadOwns says peer is Codex thread threadID: a Codex peer whose runtime
// session (the first of hook_session_id, runtime_session_id, session_id, as
// the daemon reads it) is the thread.
func threadOwns(peer map[string]any, threadID string) bool {
	if stringValue(peer, "backend") != "codex" {
		return false
	}
	meta, _ := peer["metadata"].(map[string]any)
	for _, key := range []string{"hook_session_id", "runtime_session_id", "session_id"} {
		if v, _ := meta[key].(string); v != "" {
			return v == threadID
		}
	}
	return false
}

func runJobs(argv []string) int {
	if len(argv) == 0 {
		return usage("advanced jobs <create|list|runs|show|update|run|retry|cancel|result>")
	}
	a := parse(argv[1:], "json")
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	method, path, body := http.MethodGet, "", any(nil)
	switch argv[0] {
	case "create":
		if len(a.pos) < 1 {
			return usage("advanced jobs create TITLE")
		}
		method, path = http.MethodPost, "/jobs"
		identity, err := cliPeerIdentity(c)
		if err != nil {
			return fatal(err)
		}
		m := map[string]any{"title": strings.Join(a.pos, " "), "kind": a.string("kind", "general"), "created_by_peer_id": identity, "visibility": a.string("visibility", "circle")}
		copyFlags(m, a, "prompt", "prompt-file", "path", "backend", "profile", "due-at", "cron", "process-scope", "continuity", "result-surface", "circle")
		copyFlagAs(m, a, "assigned-peer", "assigned_peer_id")
		copyFlagAs(m, a, "owner", "owner_peer_id")
		body = m
	case "list":
		q := url.Values{}
		addQuery(q, "state", a.string("state", ""))
		addQuery(q, "owner_peer_id", a.string("owner", ""))
		addQuery(q, "created_by_peer_id", a.string("created-by", ""))
		addQuery(q, "repowire_session_id", a.string("session", ""))
		addQuery(q, "circle", a.string("circle", ""))
		addQuery(q, "view", a.string("view", ""))
		addQuery(q, "group", a.string("group", ""))
		addQuery(q, "limit", a.string("limit", ""))
		addQuery(q, "cursor", a.string("cursor", ""))
		if a.bool("all") {
			return listAllJobs(c, q)
		}
		if q.Has("limit") || q.Has("cursor") || q.Has("group") {
			page, err := jobsPage(c, q)
			if err != nil {
				return fatal(err)
			}
			printJSON(page)
			return 0
		}
		if len(q) == 0 {
			return listJobsSummary(c)
		}
		path = pathQuery("/jobs", q)
	case "runs":
		if len(a.pos) != 1 {
			return usage("advanced jobs runs CALENDAR_ID [--limit N] [--cursor CURSOR]")
		}
		q := url.Values{}
		addQuery(q, "limit", a.string("limit", ""))
		addQuery(q, "cursor", a.string("cursor", ""))
		path = pathQuery("/jobs/"+url.PathEscape(a.pos[0])+"/runs", q)
	case "show":
		if len(a.pos) < 1 {
			return usage("advanced jobs show JOB_ID")
		}
		path = "/jobs/" + url.PathEscape(a.pos[0]) + "/status"
	case "update":
		if len(a.pos) < 1 {
			return usage("advanced jobs update JOB_ID --state STATE")
		}
		method, path = http.MethodPatch, "/jobs/"+url.PathEscape(a.pos[0])
		m := map[string]any{"state": a.string("state", "")}
		copyFlags(m, a, "attempt-id", "reason", "phase", "note", "result-summary")
		body = m
	case "run", "retry":
		if len(a.pos) < 1 {
			return usage("advanced jobs " + argv[0] + " JOB_ID")
		}
		method, path = http.MethodPost, "/jobs/"+url.PathEscape(a.pos[0])+"/"+argv[0]
		body = map[string]any{}
	case "cancel":
		if len(a.pos) < 1 {
			return usage("advanced jobs cancel JOB_ID")
		}
		method, path = http.MethodPost, "/jobs/"+url.PathEscape(a.pos[0])+"/cancel"
		requestedBy := a.string("requested-by", "")
		if requestedBy == "" {
			requestedBy, err = cliPeerIdentity(c)
			if err != nil {
				return fatal(err)
			}
		}
		body = map[string]any{"requested_by_peer_id": requestedBy, "reason": a.string("reason", "cancel_requested")}
	case "result":
		if len(a.pos) < 1 {
			return usage("advanced jobs result JOB_ID")
		}
		path = "/jobs/" + url.PathEscape(a.pos[0]) + "/result"
	default:
		return usage("advanced jobs <create|list|runs|show|update|run|retry|cancel|result>")
	}
	result, err := c.request(method, path, body)
	if err != nil {
		return fatal(err)
	}
	printJSON(result)
	return 0
}

// jobsPage asks for one page of jobs. A daemon that pages always answers with
// next_cursor; an older one ignores the paging parameters and sends its
// complete list, which is right for --all and --limit but not for a --group
// it never applied, so that is an error rather than a wrong list.
func jobsPage(c *client, q url.Values) (map[string]any, error) {
	page, err := c.request(http.MethodGet, pathQuery("/jobs", q), nil)
	if err != nil {
		return nil, err
	}
	if _, paged := page["next_cursor"]; !paged && q.Get("group") != "" {
		return nil, fmt.Errorf("--group needs a daemon that pages jobs; this one sent its complete list (use --state, or update the daemon)")
	}
	return page, nil
}

// jobsSummaryPage is how many jobs a bare `jobs list` shows per group.
const jobsSummaryPage = 50

// listJobsSummary is a bare `jobs list`: what needs looking at, small enough
// for any store (1,600 finished jobs are 24 MB in full): the active jobs, then the ones that need you
// (failed or unavailable in the last 7 days), as summaries, each group's first
// page, and how to ask for the rest. --all, a filter, --group or --limit
// give the full forms.
func listJobsSummary(c *client) int {
	out := map[string]any{}
	var more []string
	for _, group := range []string{"active", "attention"} {
		q := url.Values{"view": {"summary"}, "group": {group}, "limit": {strconv.Itoa(jobsSummaryPage)}}
		page, err := jobsPage(c, q)
		if err != nil {
			return fatal(err)
		}
		out[group] = page["work"]
		if group == "active" {
			out["recurring"] = page["recurring"]
		}
		if cursor, _ := page["next_cursor"].(string); cursor != "" {
			more = append(more, fmt.Sprintf("more %s: jobs list --group %s --view summary --limit %d --cursor %s", group, group, jobsSummaryPage, cursor))
		}
	}
	more = append(more, "closed and older work: jobs list --group closed --view summary --limit 50; everything: jobs list --all")
	out["more"] = more
	printJSON(out)
	return 0
}

// listAllJobs prints every job as one list (jobs list --all).
func listAllJobs(c *client, q url.Values) int {
	all, err := walkJobs(c, q)
	if err != nil {
		return fatal(err)
	}
	printJSON(all)
	return 0
}

// walkJobs follows next_cursor to the last page and returns one merged
// object: every work item, the first page's recurring entries, and
// next_cursor null. An older daemon answers the first request with its
// complete list and no next_cursor, which ends the walk.
func walkJobs(c *client, q url.Values) (map[string]any, error) {
	if q.Get("limit") == "" {
		q.Set("limit", "500")
	}
	var merged map[string]any
	var work []any
	for {
		page, err := jobsPage(c, q)
		if err != nil {
			return nil, err
		}
		if merged == nil {
			merged = page
		}
		items, _ := page["work"].([]any)
		work = append(work, items...)
		next, _ := page["next_cursor"].(string)
		if next == "" {
			break
		}
		q.Set("cursor", next)
	}
	if work == nil {
		work = []any{}
	}
	merged["work"], merged["next_cursor"] = work, nil
	return merged, nil
}

func runSchedule(argv []string) int {
	if len(argv) == 0 {
		return usage("advanced schedule <self|create|list|delete>")
	}
	a := parse(argv[1:], "cron")
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	switch argv[0] {
	case "self", "create":
		offset := 0
		identity, err := cliPeerIdentity(c)
		if err != nil {
			return fatal(err)
		}
		to := identity
		if argv[0] == "create" {
			if len(a.pos) < 3 {
				return usage("advanced schedule create TO WHEN TEXT --from-peer FROM")
			}
			to = a.pos[0]
			offset = 1
		} else if len(a.pos) < 2 {
			return usage("advanced schedule self WHEN TEXT")
		}
		when, text := a.pos[offset], strings.Join(a.pos[offset+1:], " ")
		body := map[string]any{"from_peer": first(a.string("from-peer", ""), identity), "to_peer": to, "text": text, "kind": a.string("kind", "notify")}
		if a.bool("cron") {
			body["cron"] = when
		} else {
			fire, err := parseWhen(when)
			if err != nil {
				return fatal(err)
			}
			body["fire_at"] = fire
		}
		if circle := a.string("circle", ""); circle != "" {
			body["circle"] = circle
		}
		result, err := c.request(http.MethodPost, "/schedules", body)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	case "list":
		q := url.Values{}
		addQuery(q, "from_peer", a.string("from-peer", ""))
		result, err := c.request(http.MethodGet, pathQuery("/schedules", q), nil)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	case "delete":
		if len(a.pos) < 1 {
			return usage("advanced schedule delete ID")
		}
		_, err := c.request(http.MethodDelete, "/schedules/"+url.PathEscape(a.pos[0]), nil)
		if err != nil {
			return fatal(err)
		}
		fmt.Println("deleted schedule", a.pos[0])
		return 0
	default:
		return usage("advanced schedule <self|create|list|delete>")
	}
}

func runSession(argv []string) int {
	if len(argv) < 2 || argv[0] != "resume" {
		return usage("advanced session resume SESSION_ID [--dry-run]")
	}
	a := parse(argv[2:], "dry-run", "json")
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	body := map[string]any{"repowire_session_id": argv[1], "dry_run": a.bool("dry-run")}
	copyFlags(body, a, "profile", "message")
	result, err := c.request(http.MethodPost, "/sessions/resume", body)
	if err != nil {
		return fatal(err)
	}
	printJSON(result)
	return 0
}
func runTrace(argv []string) int {
	if len(argv) < 1 {
		return usage("advanced trace TRACE_ID")
	}
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	result, err := c.request(http.MethodGet, "/traces/"+url.PathEscape(argv[0]), nil)
	if err != nil {
		return fatal(err)
	}
	printJSON(result)
	for _, raw := range anySlice(result["stages"]) {
		stage, _ := raw.(map[string]any)
		if stringValue(stage, "status") == "fail" {
			return 1
		}
	}
	return 0
}

// runWhy replays the ask threads recorded as Repowire-Thread trailers on a
// commit. Git owns the trailer parsing; the daemon's trace ledger owns the text.
func runWhy(argv []string) int {
	a := parse(argv, "json")
	commit := "HEAD"
	if len(a.pos) > 0 {
		commit = a.pos[0]
	}
	if out, err := exec.Command("git", "rev-parse", "--is-inside-work-tree").Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		return fatal(fmt.Errorf("why: not inside a git repository"))
	}
	trailers := func(key string) ([]string, error) {
		out, err := exec.Command("git", "log", "-1", "--format=%(trailers:key="+key+",valueonly)", commit).Output()
		if err != nil {
			return nil, fmt.Errorf("why: git cannot resolve %s", commit)
		}
		return strings.Fields(string(out)), nil
	}
	threads, err := trailers("Repowire-Thread")
	if err != nil {
		return fatal(err)
	}
	sessions, _ := trailers("Repowire-Session")
	if len(threads) == 0 && len(sessions) == 0 {
		fmt.Println("no Repowire trailers on " + commit)
		return 0
	}
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	report := map[string]any{"commit": commit, "sessions": sessions, "threads": []any{}}
	for _, cid := range threads {
		trace, err := c.request(http.MethodGet, "/traces/"+url.PathEscape(cid), nil)
		if err != nil {
			trace = map[string]any{"trace_id": cid, "error": err.Error()}
		}
		report["threads"] = append(report["threads"].([]any), trace)
	}
	if a.bool("json") {
		printJSON(report)
		return 0
	}
	for _, session := range sessions {
		fmt.Println("session  " + session)
	}
	for _, raw := range report["threads"].([]any) {
		trace, _ := raw.(map[string]any)
		fmt.Println()
		fmt.Println("thread   " + stringValue(trace, "trace_id"))
		if msg := stringValue(trace, "error"); msg != "" {
			fmt.Println("         " + msg)
			continue
		}
		for _, rawStage := range anySlice(trace["stages"]) {
			stage, _ := rawStage.(map[string]any)
			printWhyStage(os.Stdout, stage)
		}
	}
	return 0
}

func runShare(argv []string) int {
	a := parse(argv, "rw", "list")
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	if a.bool("list") {
		result, err := c.request(http.MethodGet, "/shares", nil)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	}
	if id := a.string("revoke", ""); id != "" {
		_, err := c.request(http.MethodDelete, "/shares/"+url.PathEscape(id), nil)
		if err != nil {
			return fatal(err)
		}
		fmt.Println("revoked share", id)
		return 0
	}
	if len(a.pos) < 1 {
		return usage("advanced share PEER [--rw] [--ttl SECS]")
	}
	body := map[string]any{"peer_name": a.pos[0], "permissions": map[bool]string{true: "rw", false: "ro"}[a.bool("rw")]}
	if ttl := a.integer("ttl", 0); ttl > 0 {
		body["ttl_secs"] = ttl
	}
	result, err := c.request(http.MethodPost, "/shares", body)
	if err != nil {
		return fatal(err)
	}
	printJSON(result)
	return 0
}

// printStaleHooks says, for a person, which agents' hooks run an older
// binary and what rehook --stale did with each (#703); 1 when one could not
// be replaced.
func printStaleHooks(result map[string]any) int {
	peers, _ := result["peers"].([]any)
	applied, _ := result["applied"].(bool)
	if len(peers) == 0 {
		fmt.Printf("Every agent's hook runs this daemon's build (%v).\n", result["daemon_build"])
		return 0
	}
	code := 0
	for _, raw := range peers {
		p, _ := raw.(map[string]any)
		build, _ := p["hook_build"].(string)
		if build == "" {
			build = "an older build"
		}
		switch {
		case p["error"] != nil:
			code = 1
			fmt.Printf("  %v: hook on %s; not replaced: %v\n", p["display_name"], build, describeError(p["error"]))
		case applied:
			fmt.Printf("  %v: hook on %s, replaced\n", p["display_name"], build)
		default:
			fmt.Printf("  %v: hook on %s\n", p["display_name"], build)
		}
	}
	if !applied {
		fmt.Printf("%d agent hook(s) run an older binary than this daemon (%v). Replace them with: repowire peers rehook --stale --apply\n", len(peers), result["daemon_build"])
	}
	return code
}

// describeError is a refusal's sentence: its detail or hint, else the value.
func describeError(v any) string {
	if m, ok := v.(map[string]any); ok {
		for _, k := range []string{"detail", "hint", "error"} {
			if s, _ := m[k].(string); s != "" {
				return s
			}
		}
	}
	return fmt.Sprint(v)
}

// peerBoolFlags are the `repowire peer` flags that take no value.
var peerBoolFlags = []string{"all-machines", "show-offline", "dry-run", "json", "fix", "apply", "register", "force", "fresh", "wait", "status", "cancel", "unread", "peek", "expect-reply", "withdraw", "stale"}

// printRestartOutcome summarizes a restart result for a human on stderr (stdout
// stays the JSON result) and returns the exit code: 1 when it failed.
func printRestartOutcome(r map[string]any) int {
	launch, _ := r["would_run"].(map[string]any)
	for _, warning := range anySlice(r["warnings"]) {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
	switch stringValue(r, "outcome") {
	case "restarted":
		fmt.Fprintf(os.Stderr, "restarted %s: %s -> %s (%s)\n", stringValue(r, "display_name"), stringValue(r, "old_peer_id"), stringValue(r, "new_peer_id"), stringValue(r, "resume_mode"))
	case "in_progress":
		fmt.Fprintf(os.Stderr, "restart %s in progress at stage %s; check with: repowire peers restart %s --status\n", stringValue(r, "restart_id"), stringValue(r, "stage"), stringValue(r, "display_name"))
	case "failed":
		failed, _ := r["failed"].(map[string]any)
		fmt.Fprintf(os.Stderr, "restart failed at %s: %s\n", stringValue(failed, "stage"), stringValue(failed, "reason"))
		if hint := stringValue(failed, "hint"); hint != "" {
			fmt.Fprintln(os.Stderr, hint)
		}
		if r["needs_manual_relaunch"] == true {
			fmt.Fprintln(os.Stderr, "needs manual relaunch:")
		} else {
			fmt.Fprintln(os.Stderr, "launch command, for reference (do not run it while a runtime for this session is alive):")
		}
		fmt.Fprintln(os.Stderr, "  "+stringValue(launch, "manual"))
		return 1
	}
	return 0
}

func contradictionExit(result map[string]any) int {
	for _, raw := range anySlice(result["contradictions"]) {
		item, _ := raw.(map[string]any)
		if stringValue(item, "severity") == "error" {
			return 1
		}
	}
	return 0
}

func hasInboundContradiction(result map[string]any) bool {
	for _, raw := range anySlice(result["contradictions"]) {
		item, _ := raw.(map[string]any)
		switch stringValue(item, "code") {
		case "ONLINE_BUT_NO_WS", "PANE_MISSING", "HOOK_PEERID_MISMATCH":
			return true
		}
	}
	return false
}
func copyFlags(body map[string]any, a args, names ...string) {
	for _, name := range names {
		if value := a.string(name, ""); value != "" {
			body[strings.ReplaceAll(name, "-", "_")] = value
		}
	}
}
func copyFlagAs(body map[string]any, a args, flag, key string) {
	if value := a.string(flag, ""); value != "" {
		body[key] = value
	}
}

const daemonUsage = "daemon <start|stop|restart|status|logs|run|uninstall>"

func runDaemonCommand(argv []string) int {
	if len(argv) == 0 {
		return usage(daemonUsage)
	}
	switch argv[0] {
	case "restart", "uninstall":
		return runService(argv)
	case "logs":
		return runDaemonLogs(argv[1:])
	case "run":
		if len(argv) > 1 && (argv[1] == "telegram" || argv[1] == "slack") {
			return runBot(argv[1], append([]string{"start"}, argv[2:]...))
		}
		return execServe(argv[1:]...)
	case "start":
		if parse(argv[1:], "foreground").bool("foreground") {
			return execServe()
		}
		if err := installService(); err != nil {
			return fatal(err)
		}
		fmt.Println("daemon started")
		return 0
	case "stop":
		if err := stopService(); err != nil {
			return fatal(err)
		}
		fmt.Println("daemon stopped")
		return 0
	case "status":
		return serviceStatus()
	default:
		return usage(daemonUsage)
	}
}

func runConfig(argv []string) int {
	if len(argv) == 0 {
		return usage("advanced config <show|path|get KEY|check [--file PATH] [--require relay,telegram,slack]>")
	}
	path := config.Path()
	switch argv[0] {
	case "path":
		fmt.Println(path)
		return 0
	case "check":
		a := parse(argv[1:])
		var require []string
		if r := a.string("require", ""); r != "" {
			require = strings.Split(r, ",")
		}
		return configCheck(a.string("file", path), require, os.Stdout)
	case "show":
		raw, err := os.ReadFile(path)
		if err != nil {
			return fatal(err)
		}
		fmt.Print(string(raw))
		return 0
	case "get":
		if len(argv) < 2 {
			return usage("advanced config get KEY")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fatal(err)
		}
		var value any
		if err := yaml.Unmarshal(raw, &value); err != nil {
			return fatal(err)
		}
		for _, key := range strings.Split(argv[1], ".") {
			current, ok := value.(map[string]any)
			if !ok {
				return fatal(fmt.Errorf("config key not found: %s", argv[1]))
			}
			value, ok = current[key]
			if !ok {
				return fatal(fmt.Errorf("config key not found: %s", argv[1]))
			}
		}
		printJSON(value)
		return 0
	default:
		return usage("advanced config <show|path|get KEY>")
	}
}
func abs(path string) string {
	value, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return value
}
func mustGetwd() string         { cwd, _ := os.Getwd(); return cwd }
func jsonText(value any) string { return fmt.Sprint(value) }

var _ = time.Now

// configCheck loads a config file the way the daemon will and reports every
// load warning and which subsystems come up. Exit 1: the daemon would refuse
// the file. Exit 2: a subsystem named in require would be off.
func configCheck(path string, require []string, w io.Writer) int {
	fmt.Fprintln(w, "config:", path)
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintln(w, "fatal:", err)
		return 1
	}
	cfg, err := config.LoadFile(path)
	if err != nil {
		fmt.Fprintln(w, "fatal:", err)
		return 1
	}
	for _, warning := range cfg.Warnings {
		fmt.Fprintln(w, "warning:", warning)
	}
	set := func(v string) string {
		if v == "" {
			return "unset"
		}
		return "set"
	}
	on := map[string]bool{
		"relay":    cfg.Relay.Enabled && cfg.Relay.APIKey != "",
		"telegram": cfg.Telegram.BotToken != "" && cfg.Telegram.ChatID != "",
		"slack":    cfg.Slack.BotToken != "" && cfg.Slack.AppToken != "" && cfg.Slack.ChannelID != "",
	}
	state := func(name string) string {
		if on[name] {
			return "enabled"
		}
		return "off"
	}
	fmt.Fprintf(w, "daemon: %s:%d\n", cfg.Daemon.Host, cfg.Daemon.Port)
	fmt.Fprintf(w, "relay: %s (enabled=%v, url %s, api_key %s)\n", state("relay"), cfg.Relay.Enabled, relayEndpoint(cfg.Relay.URL), set(cfg.Relay.APIKey))
	fmt.Fprintf(w, "telegram: %s (bot_token %s, chat_id %s)\n", state("telegram"), set(cfg.Telegram.BotToken), set(cfg.Telegram.ChatID))
	fmt.Fprintf(w, "slack: %s\n", state("slack"))
	mcp := cfg.Daemon.MCPHTTP
	fmt.Fprintf(w, "mcp_http: enabled=%v bind=%s require_auth=%v\n", mcp.Enabled, mcp.Bind, mcp.RequireAuth)
	tools := strings.Join(cfg.Approvals.Tools, ",")
	if tools == "" {
		tools = "none"
	}
	fmt.Fprintf(w, "approvals: tools=%s timeout=%gs\n", tools, cfg.Approvals.TimeoutSeconds)
	fmt.Fprintf(w, "retention: content_days=%g records_days=%g copies=%d\n", cfg.Retention.ContentDays, cfg.Retention.RecordsDays, cfg.Retention.Copies)
	code := 0
	for _, name := range require {
		name = strings.TrimSpace(name)
		if enabled, known := on[name]; !known || !enabled {
			fmt.Fprintf(w, "REQUIRED %s IS NOT ENABLED\n", name)
			code = 2
		}
	}
	return code
}

// relayEndpoint shows only the scheme and host of the relay URL: userinfo,
// path and query can carry credentials.
func relayEndpoint(raw string) string {
	if raw == "" {
		return "unset"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "set (not a URL)"
	}
	return u.Scheme + "://" + u.Host
}

// printWhyStage renders an ask's created and closed stages with their text.
// Text removed under retention says so, so it is not mistaken for an ask or
// reply that never had any.
func printWhyStage(w io.Writer, stage map[string]any) {
	detail, _ := stage["detail"].(map[string]any)
	body := func(key string) {
		if text := stringValue(detail, key); text != "" {
			fmt.Fprintln(w, "    "+strings.ReplaceAll(text, "\n", "\n    "))
		} else if expired, _ := detail["content_expired"].(bool); expired {
			fmt.Fprintln(w, "    (text expired under retention)")
		}
	}
	switch stringValue(stage, "stage") {
	case "created":
		fmt.Fprintf(w, "  %s  @%s → @%s\n", stringValue(stage, "ts"), stringValue(detail, "from_peer"), stringValue(detail, "to_peer"))
		body("text")
	case "closed":
		fmt.Fprintf(w, "  %s  %s\n", stringValue(stage, "ts"), stringValue(detail, "close_reason"))
		body("reply")
	}
}

// daemonAdopts reports whether the daemon adopts an existing conversation
// (spawn session_id) for backend, as GET /spawn/config's session_adoption
// says. A daemon that predates adoption omits it.
// daemonContainers refuses a container the daemon does not offer a spawn,
// or any when it predates the choice (#1557).
func daemonContainers(c *client, container string) error {
	cfg, err := c.request(http.MethodGet, "/spawn/config", nil)
	if err != nil {
		return err
	}
	offered, _ := cfg["containers"].([]any)
	for _, k := range offered {
		if k == container {
			return nil
		}
	}
	if offered == nil {
		return fmt.Errorf("this daemon cannot choose a spawn's container (--container): update it (repowire daemon restart after upgrading)")
	}
	return fmt.Errorf("--container is one of %v, not %s", offered, container)
}

func daemonAdopts(c *client, backend string) error {
	cfg, err := c.request(http.MethodGet, "/spawn/config", nil)
	if err != nil {
		return err
	}
	backends, _ := cfg["session_adoption"].([]any)
	for _, b := range backends {
		if b == backend {
			return nil
		}
	}
	if backends == nil {
		return fmt.Errorf("this daemon cannot adopt a conversation (--session): update it (repowire daemon restart after upgrading)")
	}
	return fmt.Errorf("this daemon adopts a conversation (--session) only for %v, not %s", backends, backend)
}
