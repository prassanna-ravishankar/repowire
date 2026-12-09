package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type exitCode int

func (e exitCode) Error() string { return "" }

func executeRoot(argv []string) int {
	root := newRootCommand()
	root.SetArgs(argv)
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)
	if err := root.Execute(); err != nil {
		if code, ok := err.(exitCode); ok {
			return int(code)
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	return 0
}

func newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "repowire",
		Short:         "Mesh network for AI coding agents",
		Version:       Version,
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.CompletionOptions.HiddenDefaultCmd = true
	root.SetHelpFunc(renderCommandHelp)

	root.AddCommand(topCommands()...)
	root.AddCommand(aliasCommands()...)
	version := &cobra.Command{Use: "version", Short: "Print the Repowire version", Hidden: true, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		fmt.Fprintln(cmd.OutOrStdout(), Version)
		return nil
	}}
	// serve is the daemon itself, run by the service (main.go); `daemon run`
	// is its name for people.
	serve := &cobra.Command{Use: "serve [flags]", Short: "Run the daemon in the foreground", Hidden: true, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	buildUI := simple("build-ui", "Build the embedded web dashboard", runBuildUI)
	buildUI.Hidden = true
	root.AddCommand(version, serve, buildUI)
	return root
}

type leaf struct{ use, short string }

func group(use, short string, run func([]string) int, leaves []leaf) *cobra.Command {
	return groupWithKeys(use, short, use, run, leaves)
}

// groupWithKeys is group whose leaves' documented flags are keyed by
// keyPrefix, the name the handler used before the command was renamed.
func groupWithKeys(use, short, keyPrefix string, run func([]string) int, leaves []leaf) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	for _, item := range leaves {
		prefix := item.use
		if i := len(item.use); i > 0 {
			for n, r := range item.use {
				if r == ' ' {
					prefix = item.use[:n]
					break
				}
			}
		}
		child := legacy(item.use, item.short, []string{prefix}, run)
		child.ResetFlags()
		documentFlags(child, keyPrefix+" "+prefix)
		cmd.AddCommand(child)
	}
	return cmd
}

func orchestratorCommand() *cobra.Command {
	cmd := group("orchestrator", "Manage the durable orchestrator", runOrchestrator, []leaf{
		{"init [--force]", "Initialize the orchestrator workspace"}, {"diff", "Show orchestrator template drift"}, {"update", "Take this release's templates (yours kept as .bak)"}, {"start [flags]", "Start the orchestrator"},
	})
	cmd.AddCommand(group("persona", "Manage orchestrator personas", func(args []string) int { return runOrchestrator(append([]string{"persona"}, args...)) }, []leaf{
		{"list", "List personas"}, {"show NAME", "Show a persona"}, {"use NAME", "Select a persona"}, {"clear", "Clear the selected persona"},
	}))
	return cmd
}

func simple(use, short string, run func() int) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error { return codeError(run()) }}
}

func legacy(use, short string, prefix []string, run func([]string) int) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, DisableFlagParsing: true}
	documentFlags(cmd, strings.Fields(use)[0])
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		for _, arg := range args {
			if arg == "help" || arg == "--help" || arg == "-h" {
				return cmd.Help()
			}
		}
		return codeError(run(append(prefix, args...)))
	}
	return cmd
}

type documentedFlag struct {
	name, shorthand, usage string
	boolean                bool
	// hidden: still accepted, left out of help (an alias on its way out).
	hidden bool
}

func documentFlags(cmd *cobra.Command, key string) {
	for _, flag := range documentedFlags[key] {
		if flag.boolean {
			cmd.Flags().BoolP(flag.name, flag.shorthand, false, flag.usage)
		} else {
			cmd.Flags().StringP(flag.name, flag.shorthand, "", flag.usage)
		}
		if flag.hidden {
			_ = cmd.Flags().MarkHidden(flag.name)
		}
	}
}

var documentedFlags = map[string][]documentedFlag{
	"setup": {
		{name: "git-hooks", usage: "Install only the current repository commit-message hook", boolean: true},
		{name: "relay", usage: "Enable the hosted relay", boolean: true}, {name: "experimental-channels", usage: "Enable the experimental Claude channel transport", boolean: true},
		{name: "http-mcp", usage: "Accepted for compatibility; HTTP MCP is enabled by default", boolean: true}, {name: "update-checks", usage: "Enable release update checks", boolean: true},
		{name: "no-update-checks", usage: "Disable release update checks", boolean: true}, {name: "no-service", usage: "Skip user-service installation", boolean: true}, {name: "non-interactive", usage: "Use defaults without prompting", boolean: true},
	},
	"status": {{name: "check", usage: "Also check the host's tools and load the config the way the daemon will", boolean: true}, {name: "file", usage: "With --check, the config file to load"}, {name: "require", usage: "With --check, subsystems that must be configured: relay,telegram,slack"}},
	"send": {{name: "expect-reply", usage: "You need an answer: opens a thread to wait on", boolean: true}, {name: "wait", usage: "Expect a reply and block until it arrives", boolean: true}, {name: "timeout", usage: "With --wait, seconds to block"},
		{name: "forward", usage: "Hand MESSAGE_ID, a message you received, to TO instead"}, {name: "note", usage: "With --forward, why you are handing it on"}, {name: "cc", usage: "Comma-separated peers who get a copy"},
		{name: "in-reply-to", usage: "The message this replies to"}, {name: "circle", usage: "Circle used to resolve names"}, {name: "from-peer", usage: "Sender identity"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"reply": {{name: "option", usage: "The option chosen, for a structured question"}, {name: "peer", usage: "Reply as this agent"}, {name: "human", usage: "Reply as you, even in an agent's pane", boolean: true}, {name: "json", usage: "Emit JSON", boolean: true}},
	"inbox": {{name: "peer", usage: "This agent's inbox"}, {name: "human", usage: "Your inbox, even in an agent's pane", boolean: true}, {name: "unread", usage: "Agent: only unread messages", boolean: true},
		{name: "from", usage: "Agent: only messages from this sender"}, {name: "needs", usage: "You: only what needs your answer", boolean: true}, {name: "all", usage: "You: everything, newest first", boolean: true},
		{name: "limit", usage: "At most this many (one page)"}, {name: "cursor", usage: "Continue from a page's next_cursor"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"inbox read":  {{name: "peek", usage: "Leave it unread", boolean: true}, {name: "peer", usage: "This agent's message"}, {name: "human", usage: "Your inbox's item", boolean: true}, {name: "json", usage: "Emit JSON", boolean: true}},
	"daemon logs": {{name: "n", usage: "Lines to show (default 50)"}, {name: "f", usage: "Follow the log", boolean: true}},
	"link":        {{name: "pane", usage: "tmux pane id"}, {name: "backend", usage: "Agent backend"}, {name: "name", usage: "Display name"}, {name: "circle", usage: "Circle"}, {name: "cwd", usage: "Working directory"}},
	"trace":       {{name: "json", usage: "Emit JSON", boolean: true}},
	"why":         {{name: "json", usage: "Emit JSON", boolean: true}},
	"wire ls": {{name: "stuck", usage: "Only threads with a stuck signal", boolean: true}, {name: "circle", usage: "Only threads with a party in this circle"}, {name: "peer", usage: "Only threads with this party"},
		{name: "kind", usage: "ask or notify"}, {name: "state", usage: "Only this state"}, {name: "since", usage: "Activity window (90m, 24h, 7d)"}, {name: "limit", usage: "At most this many threads"},
		{name: "cursor", usage: "Resume after the previous page"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"wire show":           {{name: "json", usage: "Emit JSON", boolean: true}},
	"wire reassign":       {{name: "reason", usage: "Why the ask moves (required, at most 200 characters)"}},
	"wire nudge":          {{name: "note", usage: "A note for the holder (at most 200 characters)"}},
	"wire cancel":         {{name: "reason", usage: "Why the ask is cancelled (required; the asker receives it)"}},
	"share":               {{name: "rw", usage: "Create a read-write share", boolean: true}, {name: "list", usage: "List active shares", boolean: true}, {name: "ttl", usage: "Lifetime in seconds"}, {name: "revoke", usage: "Revoke a share id"}},
	"uninstall":           {{name: "yes", usage: "Also remove Repowire state", boolean: true}},
	"peer list":           {{name: "json", usage: "Print the daemon's answer as JSON (with relay_error and partial)", boolean: true}, {name: "all-machines", usage: "Every machine's agents through the relay, with a MACHINE column (ids as `repowire machines` prints them)", boolean: true}, {name: "show-offline", usage: "Include offline peers", boolean: true}, {name: "include-hidden", usage: "Include peers hidden from the default view (no direct input, runtime-internal threads, sub-agents with an offline parent)", boolean: true}, {name: "source", usage: "Only peers from this source: hook, codex-app-server, unknown"}},
	"peer describe":       {{name: "circle", usage: "Circle used to disambiguate the name"}},
	"peer new":            {{name: "backend", usage: "Agent backend"}, {name: "profile", usage: "Spawn profile"}, {name: "circle", usage: "Target circle"}, {name: "message", shorthand: "m", usage: "Initial prompt"}, {name: "command", usage: "Deprecated explicit launch command"}},
	"peer register":       {{name: "backend", usage: "Agent backend"}, {name: "name", usage: "Display name"}, {name: "circle", usage: "Circle"}, {name: "path", usage: "Working directory"}},
	"peer restart":        {{name: "circle", usage: "Circle used to disambiguate the name"}, {name: "dry-run", usage: "Show the reconstructed launch without stopping anything", boolean: true}, {name: "fresh", usage: "Start a fresh session instead of resuming", boolean: true}, {name: "wait", usage: "Wait for the peer to re-register (--no-wait returns at once)", boolean: true}, {name: "status", usage: "Show the latest restart result", boolean: true}, {name: "cancel", usage: "Cancel an in-flight restart", boolean: true}, {name: "message", shorthand: "m", usage: "Opening message after re-registration"}},
	"peer doctor":         {{name: "circle", usage: "Circle used to disambiguate the name"}, {name: "json", usage: "Emit JSON", boolean: true}, {name: "fix", usage: "Apply safe inbound repair", boolean: true}},
	"peer rehook":         {{name: "circle", usage: "Circle used to disambiguate the name"}, {name: "apply", usage: "Apply the repair", boolean: true}, {name: "stale", usage: "Every agent whose hook runs an older binary than the daemon (no NAME)", boolean: true}},
	"peer ask":            {{name: "circle", usage: "Circle used to resolve the peer"}, {name: "timeout", usage: "Wait timeout in seconds"}},
	"peer prune":          {{name: "dry-run", usage: "Show what would be removed", boolean: true}, {name: "force", usage: "Skip confirmation", boolean: true}},
	"peer whoami":         {{name: "register", usage: "Register before resolving", boolean: true}, {name: "peer-id", usage: "Peer id"}, {name: "name", usage: "Display name"}, {name: "backend", usage: "Agent backend"}, {name: "circle", usage: "Circle"}, {name: "path", usage: "Working directory"}},
	"peer asks":           {{name: "peer-id", usage: "Peer id"}, {name: "pane-id", usage: "tmux pane id"}, {name: "peer", usage: "Display name"}, {name: "direction", usage: "inbound, outbound, or both"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer deliveries":     {{name: "peer-id", usage: "Peer id"}, {name: "pane-id", usage: "tmux pane id"}, {name: "peer", usage: "Display name"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer ack":            {{name: "message", shorthand: "m", usage: "Reply message"}, {name: "from-peer", usage: "Sender identity"}},
	"peer decline":        {{name: "reason", shorthand: "r", usage: "Reason the ask cannot be handled"}, {name: "from-peer", usage: "Sender identity"}},
	"peer delegate":       {{name: "note", usage: "Why you are handing it over, shown to the new recipient"}, {name: "from-peer", usage: "Sender identity"}},
	"peer send":           {{name: "expect-reply", usage: "You need an answer: opens a thread to wait on", boolean: true}, {name: "wait", usage: "Expect a reply and block until it arrives", boolean: true}, {name: "timeout", usage: "With --wait, seconds to block"}, {name: "cc", usage: "Comma-separated peers who get a copy"}, {name: "in-reply-to", usage: "The message this replies to"}, {name: "circle", usage: "Circle used to resolve names"}, {name: "from-peer", usage: "Sender identity"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer reply":          {{name: "option", usage: "The option chosen, for a structured question"}, {name: "from-peer", usage: "Sender identity"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer forward":        {{name: "note", usage: "Why you are handing it on, shown to the new recipient"}, {name: "from-peer", usage: "Sender identity"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer wait":           {{name: "timeout", usage: "Seconds to block"}, {name: "from-peer", usage: "Sender identity"}},
	"peer inbox":          {{name: "peer", usage: "Peer id or display name (default: this pane's peer)"}, {name: "unread", usage: "Only unread messages", boolean: true}, {name: "from", usage: "Only messages from this sender (a name, or human)"}, {name: "limit", usage: "Maximum messages (one page, at most 500)"}, {name: "cursor", usage: "Continue from a page's next_cursor"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer messages":       {{name: "peer", usage: "Peer id or display name (default: this pane's peer)"}, {name: "unread", usage: "Only unread messages", boolean: true}, {name: "from", usage: "Only messages from this sender (a name, or human)"}, {name: "limit", usage: "Maximum messages (one page, at most 500)"}, {name: "cursor", usage: "Continue from a page's next_cursor"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer read":           {{name: "peek", usage: "Leave the message unread", boolean: true}, {name: "json", usage: "Emit JSON", boolean: true}},
	"peer delivery":       {{name: "peer", usage: "Peer id or display name (default: this pane's peer)"}},
	"peer claim-role":     {{name: "peer", usage: "Peer id or display name"}, {name: "circle", usage: "Circle"}, {name: "force", usage: "Replace a stale holder", boolean: true}},
	"jobs create":         {{name: "kind", usage: "Job kind"}, {name: "prompt", usage: "Prompt text"}, {name: "prompt-file", usage: "Prompt file"}, {name: "assigned-peer", usage: "Assigned peer"}, {name: "owner", usage: "Owner peer id"}, {name: "path", usage: "Worker path"}, {name: "backend", usage: "Worker backend"}, {name: "profile", usage: "Spawn profile"}, {name: "due-at", usage: "One-shot due time"}, {name: "cron", usage: "Cron expression"}, {name: "process-scope", usage: "per-fire or persistent"}, {name: "continuity", usage: "fresh or resume"}, {name: "result-surface", usage: "Result destination"}, {name: "circle", usage: "Circle"}, {name: "visibility", usage: "Visibility scope"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"jobs list":           {{name: "state", usage: "Filter by state"}, {name: "owner", usage: "Filter by owner"}, {name: "created-by", usage: "Filter by creator"}, {name: "session", usage: "Filter by session"}, {name: "circle", usage: "Filter by circle"}, {name: "view", usage: "full (default) or summary"}, {name: "group", usage: "With --limit, --cursor or --all: all, attention, active, recurring or closed"}, {name: "limit", usage: "One page of at most this many, newest first, with next_cursor"}, {name: "cursor", usage: "Continue from a page's next_cursor"}, {name: "all", usage: "Follow next_cursor to the end and print one list", boolean: true}, {name: "json", usage: "Emit JSON", boolean: true}},
	"jobs runs":           {{name: "limit", usage: "Page size, 1 to 100 (default 12)"}, {name: "cursor", usage: "Continue from this recurring job’s next_cursor"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"jobs show":           {{name: "json", usage: "Emit JSON", boolean: true}},
	"jobs update":         {{name: "state", usage: "New lifecycle state"}, {name: "attempt-id", usage: "Attempt id"}, {name: "reason", usage: "State reason"}, {name: "phase", usage: "Current phase"}, {name: "note", usage: "Progress note"}, {name: "result-summary", usage: "Result summary"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"jobs run":            {{name: "json", usage: "Emit JSON", boolean: true}},
	"jobs retry":          {{name: "json", usage: "Emit JSON", boolean: true}},
	"jobs cancel":         {{name: "requested-by", usage: "Requester peer id"}, {name: "reason", usage: "Cancellation reason"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"jobs result":         {{name: "json", usage: "Emit JSON", boolean: true}},
	"route replay":        {{name: "arm", usage: "Arm to score: random, jev-{claimed,attested,both}, frontier-{claimed,attested,both}, clef-{claimed,attested,both}, clef-flash-{claimed,attested,both}, or all"}, {name: "recorded", usage: "Score recorded shadow results instead of re-running the arm", boolean: true}, {name: "since", usage: "Only decisions after this RFC-3339 time"}, {name: "limit", usage: "Only the most recent N decisions"}, {name: "db", usage: "State db path (default ~/.repowire/state.db)"}, {name: "input", usage: "Replay a route reconstruct JSONL file instead of a ledger"}, {name: "arrival-seconds", usage: "hybrid-arrival: a never-asked candidate seen within N seconds is an arrival (default 600, pre-registered 2026-10-13; do not re-tune on live rows)"}, {name: "where", usage: "With --input, score only rows matching KEY=VALUE[,KEY=VALUE] over hub_bound, sender_type, recency"}, {name: "allow-paid", usage: "Allow re-running model arms (one paid provider call per row)", boolean: true}, {name: "json", usage: "Emit the report as JSON", boolean: true}, {name: "rows", usage: "Emit one JSON line per decision", boolean: true}},
	"route reconstruct":   {{name: "db", usage: "State db path (use a copy; the file is opened read-only)"}, {name: "out", usage: "Write the reconstructed dataset (JSONL) here"}, {name: "live-window", usage: "Peer counts as online if last active within this duration (default 24h)"}, {name: "exchange-ttl", usage: "Exchange and open-ask memory (default 24h, the live tracker's TTL)"}, {name: "working-window", usage: "Assistant turn this recent means working (default 5m)"}, {name: "json", usage: "Emit the summary as JSON", boolean: true}},
	"route decisionbench": {{name: "cards", usage: "Directory of one DecisionBench profile-card flavor (e.g. profiles/c2_static)"}, {name: "delegations", usage: "A Stage-2 delegations.jsonl"}, {name: "orchestrator", usage: "Model that wrote those delegations (excluded from candidates)"}, {name: "arm", usage: "Arm to score, or all"}, {name: "limit", usage: "Only the last N delegations"}, {name: "allow-paid", usage: "Allow re-running model arms (one paid provider call per row)", boolean: true}, {name: "json", usage: "Emit the report as JSON", boolean: true}, {name: "rows", usage: "Emit one JSON line per delegation", boolean: true}},
	"session resume":      {{name: "dry-run", usage: "Validate without resuming", boolean: true}, {name: "profile", usage: "Spawn profile"}, {name: "message", shorthand: "m", usage: "Resume prompt"}, {name: "json", usage: "Emit JSON", boolean: true}},
	"schedule self":       {{name: "cron", usage: "Treat time as a cron expression", boolean: true}, {name: "kind", usage: "notify or ask"}, {name: "circle", usage: "Circle"}},
	"schedule create":     {{name: "cron", usage: "Treat time as a cron expression", boolean: true}, {name: "kind", usage: "notify or ask"}, {name: "circle", usage: "Circle"}, {name: "from-peer", usage: "Sender identity"}},
	"schedule list":       {{name: "from-peer", usage: "Filter by sender"}},
	"daemon start":        {{name: "foreground", usage: "Run in the foreground", boolean: true}},
	"relay start":         {{name: "host", usage: "Bind host"}, {name: "port", usage: "Bind port"}},
	"relay generate-key":  {{name: "user-id", usage: "User id embedded in the key"}},
	"relay rotate-key":    {{name: "overlap", usage: "Keep the old key working beside the new one for this long (up to 24h, such as 2h), to move several machines; by default it is revoked at once"}, {name: "end-overlap", usage: "End an earlier --overlap now: revoke every old key still working beside the one in config.yaml", boolean: true}, {name: "now", usage: "The default; kept for one release", boolean: true, hidden: true}, {name: "keep-shares", usage: "Keep share links and OAuth grants made under the old key", boolean: true}, {name: "revoke-devices", usage: "Also revoke every paired phone (by default each keeps its own key)", boolean: true}, {name: "out-file", usage: "Also write the new key to this new file (mode 0600)"}},
	"agents create":       {{name: "path", usage: "Workspace path"}, {name: "backend", usage: "Default backend"}, {name: "force", usage: "Overwrite an existing workspace", boolean: true}, {name: "json", usage: "Emit JSON", boolean: true}},
	"memory list":         {{name: "scope", usage: "Memory scope"}, {name: "project", usage: "Project scope name"}, {name: "persona", usage: "Persona scope name"}},
	"memory search":       {{name: "all", usage: "Search every memory scope", boolean: true}, {name: "scope", usage: "Memory scope"}, {name: "project", usage: "Project scope name"}, {name: "persona", usage: "Persona scope name"}},
	"memory write":        {{name: "body", usage: "Memory contents"}, {name: "description", usage: "Short description"}, {name: "type", usage: "Memory type"}, {name: "append", usage: "Append to an existing file", boolean: true}, {name: "force", usage: "Overwrite an existing file", boolean: true}, {name: "scope", usage: "Memory scope"}, {name: "project", usage: "Project scope name"}, {name: "persona", usage: "Persona scope name"}},
	"orchestrator init":   {{name: "force", usage: "Replace the existing workspace", boolean: true}},
	"orchestrator start":  {{name: "runtime", usage: "Agent runtime"}, {name: "circle", usage: "Circle"}, {name: "profile", usage: "Spawn profile"}, {name: "service", usage: "Reserved service mode", boolean: true}},
}

func codeError(code int) error {
	if code == 0 {
		return nil
	}
	return exitCode(code)
}

func renderCommandHelp(cmd *cobra.Command, _ []string) {
	w := cmd.OutOrStdout()
	width := helpWidth(w)
	if cmd.Short != "" {
		fmt.Fprintln(w, cmd.Short)
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintf(w, "  %s", cmd.CommandPath())
	if tail := strings.TrimPrefix(cmd.Use, cmd.Name()); tail != "" {
		fmt.Fprint(w, tail)
	} else if cmd.HasAvailableSubCommands() {
		fmt.Fprint(w, " [command]")
	}
	fmt.Fprintln(w)

	if cmd.HasAvailableSubCommands() {
		fmt.Fprintln(w, "\nCommands:")
		nameWidth := 0
		for _, child := range cmd.Commands() {
			if child.IsAvailableCommand() && len(child.Name()) > nameWidth {
				nameWidth = len(child.Name())
			}
		}
		for _, child := range cmd.Commands() {
			if !child.IsAvailableCommand() {
				continue
			}
			indent := nameWidth + 4
			lines := wrapWords(child.Short, max(20, width-indent))
			fmt.Fprintf(w, "  %-*s  %s\n", nameWidth, child.Name(), lines[0])
			for _, line := range lines[1:] {
				fmt.Fprintf(w, "%*s%s\n", indent, "", line)
			}
		}
	}
	if flags := strings.TrimRight(cmd.LocalFlags().FlagUsagesWrapped(max(20, width-2)), "\n"); strings.TrimSpace(flags) != "" {
		fmt.Fprintln(w, "\nFlags:")
		fmt.Fprintln(w, flags)
	}
	if cmd.HasAvailableSubCommands() {
		fmt.Fprintf(w, "\nUse %q for more information.\n", cmd.CommandPath()+" [command] --help")
	}
}

func helpWidth(w io.Writer) int {
	if file, ok := w.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		if width, _, err := term.GetSize(int(file.Fd())); err == nil && width > 0 {
			return width
		}
	}
	return 80
}

func wrapWords(value string, width int) []string {
	words := strings.Fields(value)
	if len(words) == 0 {
		return []string{""}
	}
	lines := []string{words[0]}
	for _, word := range words[1:] {
		last := len(lines) - 1
		if len([]rune(lines[last]))+1+len([]rune(word)) <= width {
			lines[last] += " " + word
		} else {
			lines = append(lines, word)
		}
	}
	return lines
}
