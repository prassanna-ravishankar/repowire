package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/logfile"
	"github.com/spf13/cobra"
)

// The CLI's thirteen commands. Each is a thin door onto the handlers the
// older names used; those names stay as hidden aliases for one release
// (aliases.go).

var runtimeBackends = []struct{ name, backend string }{
	{"claude", "claude-code"}, {"codex", "codex"}, {"opencode", "opencode"}, {"pi", "pi"},
}

func topCommands() []*cobra.Command {
	return []*cobra.Command{
		setupCommand(),
		statusCommand(),
		simple("update", "Update Repowire to the latest release", runUpdate),
		leafCmd("uninstall [RUNTIME] [--yes]", "Remove Repowire's integrations, or one runtime's", "uninstall", runUninstall),
		daemonCommand(),
		machinesCmd(),
		peersCommand(),
		hiddenCmd(leafCmd("rehook [NAME_OR_ID] [flags]", "Short for peers rehook", "peer rehook", prefixed(runPeer, "rehook"))),
		leafCmd("spawn PATH [flags]", "Start a new agent in PATH", "peer new", prefixed(runPeer, "new")),
		leafCmd("send TO MESSAGE [flags]", "Send mail; --wait blocks for the reply, --forward MESSAGE_ID hands a message on", "send", runSend),
		leafCmd("reply MESSAGE_ID [MESSAGE] [flags]", "Reply to a message: as this agent (its Codex thread or tmux pane), or as you at a plain terminal; --withdraw withdraws one you sent, MESSAGE as the reason", "reply", runReply),
		inboxCmd(),
		orchestratorCommand(),
		advancedCommand(),
	}
}

// hiddenCmd keeps cmd working but out of help: a short form of a command
// documented elsewhere, so the top level stays small.
func hiddenCmd(cmd *cobra.Command) *cobra.Command {
	cmd.Hidden = true
	return cmd
}

// leafCmd is a command whose flags its handler parses; flagKey names its
// documented flags.
func leafCmd(use, short, flagKey string, run func([]string) int) *cobra.Command {
	cmd := legacy(use, short, nil, run)
	cmd.ResetFlags()
	documentFlags(cmd, flagKey)
	return cmd
}

func prefixed(run func([]string) int, prefix ...string) func([]string) int {
	return func(args []string) int { return run(append(append([]string{}, prefix...), args...)) }
}

func setupCommand() *cobra.Command {
	cmd := leafCmd("setup [RUNTIME] [flags]", "Install Repowire and connect every detected agent runtime, or only RUNTIME", "setup", runSetup)
	for _, rt := range runtimeBackends {
		name, backend := rt.name, rt.backend
		child := leafCmd(name, "Connect "+name+" only", "", func(args []string) int {
			if len(args) > 0 {
				return usage("setup " + name)
			}
			return runRuntimeInstall(backend, []string{"install"})
		})
		if backend != name {
			child.Aliases = []string{backend}
		}
		cmd.AddCommand(child)
	}
	cmd.AddCommand(leafCmd("link --pane PANE --backend BACKEND [flags]", "Link an existing tmux pane to the mesh", "link", runLink))
	for _, surface := range []string{"telegram", "slack"} {
		name := surface
		cmd.AddCommand(leafCmd(name, "Run the "+name+" bridge as a service (its keys go in config.yaml first)", "", func(args []string) int { return runSetupSurface(name, args) }))
	}
	return cmd
}

// runSetupSurface checks a phone surface's keys and installs the services,
// which run every configured surface.
func runSetupSurface(name string, argv []string) int {
	if len(argv) > 0 {
		return usage("setup " + name)
	}
	cfg, err := config.Load()
	if err != nil {
		return fatal(err)
	}
	var missing []string
	need := map[string][][2]string{
		"telegram": {{"telegram.bot_token", cfg.Telegram.BotToken}, {"telegram.chat_id", cfg.Telegram.ChatID}},
		"slack":    {{"slack.bot_token", cfg.Slack.BotToken}, {"slack.app_token", cfg.Slack.AppToken}, {"slack.channel_id", cfg.Slack.ChannelID}},
	}[name]
	for _, key := range need {
		if key[1] == "" {
			missing = append(missing, key[0])
		}
	}
	if len(missing) > 0 {
		return fatal(fmt.Errorf("%s is not configured: set %s in %s, then run `repowire setup %s` again", name, strings.Join(missing, ", "), config.Path(), name))
	}
	if err := installService(); err != nil {
		return fatal(err)
	}
	fmt.Println(name, "bridge running as a service")
	return 0
}

func statusCommand() *cobra.Command {
	return leafCmd("status [--check] [--file PATH] [--require relay,telegram,slack]", "Show daemon, runtime and integration status; --check also checks the host and config", "status", runStatusCommand)
}

func runStatusCommand(argv []string) int {
	a := parse(argv, "check")
	if len(a.pos) > 0 {
		return usage("status [--check] [--file PATH] [--require relay,telegram,slack]")
	}
	if !a.bool("check") {
		return runStatus()
	}
	code := runDoctor()
	var require []string
	if r := a.string("require", ""); r != "" {
		require = strings.Split(r, ",")
	}
	fmt.Println()
	if check := configCheck(a.string("file", config.Path()), require, os.Stdout); check != 0 {
		return check
	}
	return code
}

func daemonCommand() *cobra.Command {
	return group("daemon", "Run and control the daemon and its services", runDaemonCommand, []leaf{
		{"start [--foreground]", "Install and start the services"}, {"stop", "Stop the services"},
		{"restart [daemon|bridge|all]", "Restart the daemon, the Codex bridge, or both"}, {"status", "Show service status"},
		{"logs [daemon|telegram|slack|bridge] [-n N] [-f]", "Show a service's log"},
		{"run [telegram|slack] [flags]", "Run the daemon, or a phone bridge, in the foreground"},
		{"uninstall", "Remove the services"},
	})
}

func machinesCmd() *cobra.Command {
	cmd := group("machines", "List the owner's machines, and choose the home machine", runMachines, []leaf{
		{"list [--json]", "Every online machine: what it can spawn and do, and which is home"},
		{"home MACHINE_ID", "Make MACHINE_ID the home machine: the human's inbox and where surfaces go"},
	})
	cmd.RunE = func(*cobra.Command, []string) error { return codeError(runMachines(nil)) }
	return cmd
}

func peersCommand() *cobra.Command {
	cmd := groupWithKeys("peers", "List and manage the agents on the mesh", "peer", runPeer, []leaf{
		{"list [flags]", "List agents (the default)"}, {"describe NAME_OR_ID [flags]", "Show one agent"}, {"whoami [flags]", "Show this agent (its Codex thread or tmux pane)"},
		{"restart NAME_OR_ID [flags]", "Restart and resume an agent"}, {"doctor NAME_OR_ID [flags]", "Diagnose an agent"}, {"rehook NAME_OR_ID | --stale [flags]", "Repair inbound delivery; --stale: every hook on an older binary"},
		{"register [flags]", "Register an agent"}, {"unregister NAME_OR_ID", "Retire an agent"}, {"prune [flags]", "Remove offline agents"},
		{"claim-role orchestrator [flags]", "Claim the orchestrator role"}, {"delivery push|pull [flags]", "Choose full messages or one-line nudges"},
		{"asks [flags]", "List an agent's open asks"}, {"deliveries [flags]", "Drain queued deliveries"},
	})
	cmd.Args = cobra.ArbitraryArgs
	cmd.DisableFlagParsing = true
	cmd.RunE = func(c *cobra.Command, args []string) error {
		for _, arg := range args {
			if arg == "help" || arg == "--help" || arg == "-h" {
				return c.Help()
			}
		}
		if a := parse(args, peerBoolFlags...); len(a.pos) > 0 {
			return fmt.Errorf("unknown peers command %q; see repowire peers --help", a.pos[0])
		}
		return codeError(runPeer(append([]string{"list"}, args...)))
	}
	return cmd
}

func inboxCmd() *cobra.Command {
	cmd := leafCmd("inbox [--peer NAME|--human] [flags]", "Your mail: this agent's (its Codex thread or tmux pane), or yours at a plain terminal", "inbox", runInboxCommand)
	cmd.AddCommand(
		leafCmd("read ID [--peek] [--json]", "Show one message and mark it read", "inbox read", prefixed(runInboxCommand, "read")),
		leafCmd("wait ID [--timeout S]", "Block for the reply to a send that expects one", "peer wait", prefixed(runPeer, "wait")),
		leafCmd("send [@PEER] TEXT", "As you: message the orchestrator, or @PEER", "", prefixed(runInbox, "send")),
		leafCmd("forward ITEM_ID @PEER [NOTE]", "As you: forward an item", "", prefixed(runInbox, "forward")),
	)
	cmd.AddCommand(inboxAliases()...)
	return cmd
}

func advancedCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "advanced", Short: "Jobs, schedules, sessions, shares, the wire, tracing and more", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	cmd.AddCommand(advancedChildren()...)
	return cmd
}

// advancedChildren are the commands most people never need. Their old top
// level names are aliases of these (aliases.go).
func advancedChildren() []*cobra.Command {
	wire := group("wire", "Show ask and notify threads across every circle (metadata only)", runWire, []leaf{
		{"ls [--stuck] [--circle C] [--peer P] [--kind ask|notify] [--state S] [--since 24h] [--limit N] [--cursor C] [--json]", "List threads, newest activity first"},
		{"show THREAD_ID [--json]", "Show one thread's envelope and stage timeline"},
		{"reassign THREAD_ID PEER --reason R", "Move an open ask to another peer (operator; needs the daemon token)"},
		{"nudge THREAD_ID [--note N]", "Remind an open ask's holder, at most every 10 minutes (operator)"},
		{"cancel THREAD_ID --reason R", "Cancel an open ask; the asker gets the reason (operator)"},
		{"visibility PEER visible|private", "Set whether orchestrators may act on a peer's threads (operator)"},
	})
	wire.RunE = func(*cobra.Command, []string) error { return codeError(runWire(nil)) }
	return []*cobra.Command{
		group("jobs", "Create and control durable jobs", runJobs, []leaf{
			{"create TITLE [flags]", "Create a job"}, {"list [flags]", "List jobs"}, {"runs CALENDAR_ID [flags]", "Page a recurring job’s recorded runs"}, {"show JOB_ID [--json]", "Show a job"}, {"update JOB_ID [flags]", "Update a job"},
			{"run JOB_ID [--json]", "Run a job"}, {"retry JOB_ID [--json]", "Retry a job"}, {"cancel JOB_ID [flags]", "Cancel a job"}, {"result JOB_ID [--json]", "Show a job result"},
		}),
		group("schedule", "Schedule mesh messages (your runtime's own scheduler is usually the better tool)", runSchedule, []leaf{
			{"self WHEN_OR_CRON TEXT [flags]", "Schedule a message to this peer"}, {"create PEER WHEN_OR_CRON TEXT [flags]", "Schedule a message to another peer"},
			{"list [flags]", "List schedules"}, {"delete SCHEDULE_ID", "Delete a schedule"},
		}),
		group("session", "Control durable sessions", runSession, []leaf{{"resume SESSION_ID [flags]", "Resume a durable session"}}),
		legacy("share PEER [flags]", "Create, list, or revoke relay share links", nil, runShare),
		wire,
		legacy("trace TRACE_ID [--json]", "Show delivery stages for a message", nil, runTrace),
		legacy("why [COMMIT] [--json]", "Show the mesh conversations behind a commit", nil, runWhy),
		group("route", "Ask routing", runRoute, []leaf{{"show", "Show the routing strategy, recording and shadow arms"}}),
		group("container", "Spawned agents' container (rfcs/agent-container.md)", runContainer, []leaf{
			{"report [--since 7d] [--db PATH] [--json]", "Summarise the exit-watch soak: tmux offline signals the agent's own exit confirmed or refuted"},
		}),
		group("memory", "Manage Repowire memory files", runMemory, []leaf{
			{"path", "Print the memory path"}, {"list [flags]", "List memory files"}, {"show NAME", "Show a memory file"}, {"search QUERY [flags]", "Search memory"},
			{"write NAME --body TEXT [flags]", "Write memory"},
		}),
		group("agents", "Create durable agent workspaces", runAgents, []leaf{{"create NAME [flags]", "Create an agent workspace"}}),
		group("config", "Inspect Repowire configuration", runConfig, []leaf{
			{"path", "Print the config path"}, {"show", "Print the config file"}, {"get KEY", "Read one config value"},
			{"check [--file PATH] [--require relay,telegram,slack]", "Load a config the way the daemon will (also `status --check`)"},
		}),
		group("relay", "Run the hosted relay server, rotate this machine's relay key, or pair a phone", runRelay, []leaf{
			{"start [flags]", "Start the relay server"}, {"generate-key [--user-id ID]", "Generate a relay API key"},
			{"rotate-key [--overlap DURATION] [--keep-shares] [--revoke-devices] [--out-file PATH] | --end-overlap", "Replace this machine's relay key and revoke the old one, or keep it beside the new one for --overlap"},
			{"pair", "Pair a phone: show a one-time code to scan, then approve the device that claims it"},
			{"devices [revoke KEY_ID]", "List the phones paired with this relay account, or revoke one"},
		}),
	}
}

// runSend sends mail, or with --forward MESSAGE_ID hands a received message
// to TO.
func runSend(argv []string) int { return runPeer(sendArgv(argv)) }

// sendArgv is the peer handler's argv for a send: forward MESSAGE_ID TO ...
// when --forward is given, else send TO MESSAGE ...
func sendArgv(argv []string) []string {
	for i, arg := range argv {
		switch {
		case arg == "--forward" && i+1 < len(argv):
			rest := append(append([]string{}, argv[:i]...), argv[i+2:]...)
			return append([]string{"forward", argv[i+1]}, rest...)
		case strings.HasPrefix(arg, "--forward="):
			rest := append(append([]string{}, argv[:i]...), argv[i+1:]...)
			return append([]string{"forward", strings.TrimPrefix(arg, "--forward=")}, rest...)
		}
	}
	return append([]string{"send"}, argv...)
}

// mailbox is whose mail a command reads or answers: an agent, by peer_id
// (its display name only for the "Inbox:" line), or the human when id is "".
type mailbox struct{ id, name string }

func (m mailbox) human() bool { return m.id == "" }

// mailOwner picks the mailbox: --human, --peer NAME, the identity
// REPOWIRE_PEER_ID claims, else this Codex thread's peer, else the agent registered to this tmux pane or rex block. A
// person's terminal (no pane, or a pane the daemon answers 404 for) is the
// human, said on stderr inside tmux. An agent runtime whose identity does not
// resolve, and any failure to look the pane up, stops the command instead, so
// an agent never reads or answers the human's mail by accident.
func mailOwner(c *client, argv []string) (mailbox, []string, error) {
	var rest []string
	human := false
	for _, arg := range argv {
		if arg == "--human" {
			human = true
			continue
		}
		rest = append(rest, arg)
	}
	if human {
		return mailbox{}, rest, nil
	}
	if peer := parse(rest, inboxBoolFlags...).string("peer", ""); peer != "" {
		return mailbox{id: peer, name: peer}, rest, nil
	}
	if id := os.Getenv("REPOWIRE_PEER_ID"); id != "" {
		return mailbox{id: id, name: id}, rest, nil
	}
	// A Codex thread comes before the place, as for the sender identity: a
	// pane or rex block it inherited may be another agent's (#1491 review).
	if id, err := codexThreadPeer(c); err != nil {
		return mailbox{}, nil, err
	} else if id != "" {
		return mailbox{id: id, name: id}, rest, nil
	}
	refuse := func(why string) (mailbox, []string, error) {
		return mailbox{}, nil, fmt.Errorf("%s, and this is an agent runtime (%s): pass --peer NAME, or --human to act as the human", why, agentMarker())
	}
	place := hooks.OwnPane()
	pane := place.ID
	if pane == "" {
		if agentMarker() != "" {
			return refuse("no tmux pane, rex block or REPOWIRE_PEER_ID names this agent")
		}
		return mailbox{}, rest, nil
	}
	peer, err := c.request(http.MethodGet, place.LookupPath(), nil)
	var de *daemonError
	if errors.As(err, &de) && de.status == http.StatusNotFound {
		if agentMarker() != "" {
			return refuse("no agent is registered to place " + pane)
		}
		fmt.Fprintf(os.Stderr, "repowire: no agent is registered to place %s; acting as you (human)\n", pane)
		return mailbox{}, rest, nil
	}
	if err != nil {
		return mailbox{}, nil, fmt.Errorf("could not tell which agent place %s is: %w (pass --peer NAME or --human)", pane, err)
	}
	if err := inheritedPlace(peer, pane); err != nil {
		return mailbox{}, nil, err
	}
	id := first(stringValue(peer, "peer_id"), stringValue(peer, "display_name"), stringValue(peer, "name"))
	if id == "" {
		return mailbox{}, nil, fmt.Errorf("the daemon named no agent for place %s (pass --peer NAME or --human)", pane)
	}
	return mailbox{id: id, name: first(stringValue(peer, "display_name"), stringValue(peer, "name"), id)}, rest, nil
}

// agentMarkers are the variables an agent runtime sets in the shell its tools
// run, each checked against the runtime's own code: Claude Code's CLAUDECODE;
// Codex's exec environment (CODEX_CI on every command, the thread and session
// ids when there is a thread); OpenCode's OPENCODE=1, set on its process by
// the CLI for every command and passed to its shell tool with the rest of the
// environment (1.18); Pi's PI_CODING_AGENT=true, set the same way by its CLI
// and RPC entry points (0.84); and AI_AGENT, the cross-runtime convention
// Claude Code and Pi both set, which catches a runtime not named here. A
// marker only ever refuses, so a broader one is the safe direction.
var agentMarkers = []string{"CLAUDECODE", "CODEX_CI", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "OPENCODE", "PI_CODING_AGENT", "AI_AGENT"}

// agentMarker names the first agent-runtime variable set, or "".
func agentMarker() string {
	for _, name := range agentMarkers {
		if os.Getenv(name) != "" {
			return name
		}
	}
	return ""
}

var inboxBoolFlags = []string{"unread", "json", "all", "needs", "peek"}

// runInboxCommand lists, or with read ID shows, the mail mailOwner picks.
// Its first line names whose inbox it is.
func runInboxCommand(argv []string) int {
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	return inboxAs(c, argv)
}

func inboxAs(c *client, argv []string) int {
	owner, argv, err := mailOwner(c, argv)
	if err != nil {
		return fatal(err)
	}
	reading := len(argv) > 0 && argv[0] == "read"
	if reading {
		argv = argv[1:]
	}
	a := parse(argv, inboxBoolFlags...)
	if !a.bool("json") && !reading {
		fmt.Println("Inbox:", map[bool]string{true: "you", false: owner.name}[owner.human()])
	}
	if owner.human() {
		if reading {
			if len(a.pos) != 1 {
				return usage("inbox read ID [--peek] [--json]")
			}
			show := []string{"show", a.pos[0]}
			if a.bool("json") {
				show = append(show, "--json")
			}
			if code := inboxCommand(c, show); code != 0 || a.bool("peek") {
				return code
			}
			if _, err := c.request(http.MethodPost, "/inbox/"+url.PathEscape(a.pos[0])+"/read", map[string]any{"surface": "cli"}); err != nil {
				return fatal(err)
			}
			return 0
		}
		return inboxCommand(c, append([]string{"list"}, argv...))
	}
	if !hasFlag(argv, "peer") {
		argv = append(argv, "--peer", owner.id)
	}
	if reading {
		return peerCommand(c, append([]string{"read"}, argv...))
	}
	return peerCommand(c, append([]string{"messages"}, argv...))
}

// runReply answers a message as the agent mailOwner picks, or as you.
func runReply(argv []string) int {
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	return replyAs(c, argv)
}

func replyAs(c *client, argv []string) int {
	owner, argv, err := mailOwner(c, argv)
	if err != nil {
		return fatal(err)
	}
	if owner.human() {
		return inboxCommand(c, append([]string{"reply"}, argv...))
	}
	var rest []string
	for i := 0; i < len(argv); i++ {
		if argv[i] == "--peer" && i+1 < len(argv) {
			i++
			continue
		}
		if strings.HasPrefix(argv[i], "--peer=") {
			continue
		}
		rest = append(rest, argv[i])
	}
	if !hasFlag(rest, "from-peer") {
		rest = append(rest, "--from-peer", owner.id)
	}
	return peerCommand(c, append([]string{"reply"}, rest...))
}

func hasFlag(argv []string, name string) bool {
	for _, arg := range argv {
		if arg == "--"+name || strings.HasPrefix(arg, "--"+name+"=") {
			return true
		}
	}
	return false
}

// runDaemonLogs shows a service's log: the file launchd writes on macOS,
// the user journal elsewhere.
func runDaemonLogs(argv []string) int {
	a := parse(argv, "f")
	name := "daemon"
	if len(a.pos) > 0 {
		name = a.pos[0]
	}
	logs := map[string][2]string{
		"daemon": {"daemon.log", "repowire.service"}, "telegram": {"telegram.log", "repowire-telegram.service"},
		"slack": {"slack.log", "repowire-slack.service"}, "bridge": {"codex-bridge.log", "repowire-codex.service"},
	}
	file, ok := logs[name]
	if !ok || len(a.pos) > 1 {
		return usage("daemon logs [daemon|telegram|slack|bridge] [-n N] [-f]")
	}
	lines := strconv.Itoa(a.integer("n", 50))
	if runtime.GOOS == "darwin" {
		path := logfile.Path(file[0])
		if _, err := os.Stat(path); err != nil {
			return fatal(fmt.Errorf("no %s log at %s; the services write it once `repowire daemon start` has run", name, path))
		}
		cmd := []string{"-n", lines}
		if a.bool("f") {
			// -F follows the name: the log is moved aside when it grows
			// past its limit, and -f would stay on the old file.
			cmd = append(cmd, "-F")
		}
		return runExternal("tail", append(cmd, path)...)
	}
	cmd := []string{"--user", "-u", file[1], "-n", lines, "--no-pager"}
	if a.bool("f") {
		cmd = append(cmd, "-f")
	}
	return runExternal("journalctl", cmd...)
}
