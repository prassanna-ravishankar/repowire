package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// The names before the thirteen-command CLI. Each stays for one release,
// hidden from help, runs as it did, and says on stderr what replaces it.

// renamed maps an old command path to its new one. A path not listed keeps
// the tail after its listed top level: "jobs list" is "advanced jobs list".
var renamed = map[string]string{
	"doctor": "status --check", "link": "setup link",
	"trace": "advanced trace", "why": "advanced why", "share": "advanced share",
	"jobs": "advanced jobs", "schedule": "advanced schedule", "session": "advanced session", "wire": "advanced wire",
	"route": "advanced route", "container": "advanced container", "memory": "advanced memory", "agents": "advanced agents",
	"config": "advanced config", "config check": "status --check", "relay": "advanced relay",
	"service install": "daemon start", "service start": "daemon start", "service restart": "daemon restart",
	"service status": "daemon status", "service uninstall": "daemon uninstall",
	"hooks install": "setup claude", "hooks uninstall": "uninstall claude", "hooks status": "status",
	"telegram start": "daemon run telegram", "slack start": "daemon run slack",
	"peer": "peers", "peer new": "spawn", "peer send": "send", "peer ask": "send --wait", "peer forward": "send --forward",
	"peer delegate": "send --forward", "peer reply": "reply", "peer ack": "reply ID MESSAGE", "peer decline": "reply ID REASON",
	"peer wait": "inbox wait", "peer inbox": "inbox", "peer messages": "inbox", "peer read": "inbox read",
	"inbox list": "inbox --human", "inbox show": "inbox read --human --peek", "inbox reply": "reply --human",
}

func init() {
	for _, rt := range runtimeBackends {
		renamed[rt.name+" install"] = "setup " + rt.name
		renamed[rt.name+" uninstall"] = "uninstall " + rt.name
		renamed[rt.name+" status"] = "status"
	}
}

// replacement names the command that replaces old, a path below the root.
func replacement(old string) string {
	words := strings.Fields(old)
	for n := len(words); n > 0; n-- {
		if to, ok := renamed[strings.Join(words[:n], " ")]; ok {
			return strings.Join(append([]string{to}, words[n:]...), " ")
		}
	}
	return ""
}

// aliasNote is the line an old name prints before it runs.
func aliasNote(old string) string {
	return fmt.Sprintf("repowire: `repowire %s` is now `repowire %s`; the old name goes in the next release", old, replacement(old))
}

// markAliases hides cmd and has every runnable command under it print its
// note first.
func markAliases(cmd *cobra.Command) *cobra.Command {
	cmd.Hidden = true
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		if run := c.RunE; run != nil {
			c.RunE = func(cmd *cobra.Command, args []string) error {
				path := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
				if !wantsHelp(args) && replacement(path) != "" {
					fmt.Fprintln(os.Stderr, aliasNote(path))
				}
				return run(cmd, args)
			}
		}
		for _, child := range c.Commands() {
			walk(child)
		}
	}
	walk(cmd)
	return cmd
}

func wantsHelp(args []string) bool {
	for _, arg := range args {
		if arg == "help" || arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

// aliasCommands are the old top levels the new tree does not keep.
func aliasCommands() []*cobra.Command {
	var out []*cobra.Command
	out = append(out,
		simple("doctor", "Check Repowire and host prerequisites", runDoctor),
		legacy("link --pane PANE --backend BACKEND [flags]", "Link an existing tmux pane to the mesh", nil, runLink),
		group("peer", "Inspect and control mesh peers", runPeer, []leaf{
			{"list [--show-offline]", "List peers"}, {"describe NAME_OR_ID [flags]", "Show one peer"}, {"new PATH [flags]", "Spawn a peer"},
			{"register [flags]", "Register a peer"}, {"unregister NAME_OR_ID", "Retire a peer"}, {"restart NAME_OR_ID [flags]", "Restart and resume a peer"},
			{"doctor NAME_OR_ID [flags]", "Diagnose a peer"}, {"rehook NAME_OR_ID | --stale [flags]", "Repair inbound delivery; --stale: every hook on an older binary"},
			{"send TO MESSAGE [flags]", "Send mail"}, {"reply MESSAGE_ID [MESSAGE] [flags]", "Reply to a message you received"},
			{"forward MESSAGE_ID TO [flags]", "Hand a message to a better-placed peer"}, {"wait ID [flags]", "Block for the reply to a send that expects one"},
			{"inbox [flags]", "List messages this peer received"}, {"ask NAME QUERY [flags]", "Send and wait for the reply"},
			{"prune [flags]", "Remove offline peers"}, {"whoami [flags]", "Show the current peer identity"}, {"asks [flags]", "List pending asks"},
			{"deliveries [flags]", "Drain queued deliveries"}, {"ack CORRELATION_ID [flags]", "Reply"}, {"decline CORRELATION_ID [flags]", "Reply with the reason"},
			{"delegate CORRELATION_ID PEER [flags]", "Forward"}, {"messages [flags]", "List messages this peer received"},
			{"read MESSAGE_ID [flags]", "Show one message"}, {"delivery push|pull [flags]", "Choose full messages or one-line nudges"},
			{"claim-role orchestrator [flags]", "Claim the orchestrator role"},
		}),
		group("service", "Manage installed user services", runService, []leaf{
			{"install", "Install and start services"}, {"start", "Start services"}, {"restart [daemon|bridge|all]", "Restart services"}, {"status", "Show service status"}, {"uninstall", "Remove services"},
		}),
		group("hooks", "Manage Claude Code hooks", func(args []string) int { return runRuntimeInstall("claude-code", args) }, []leaf{
			{"install", "Install hooks"}, {"uninstall", "Remove hooks"}, {"status", "Show hook status"},
		}),
	)
	out = append(out, advancedChildren()...)
	for _, rt := range runtimeBackends {
		backend := rt.backend
		out = append(out, group(rt.name, "Manage the "+rt.name+" integration", func(args []string) int { return runRuntimeInstall(backend, args) }, []leaf{
			{"install", "Install the integration"}, {"uninstall", "Remove the integration"}, {"status", "Show integration status"},
		}))
	}
	for _, bot := range []string{"telegram", "slack"} {
		name := bot
		out = append(out, group(name, "Run the "+name+" mesh peer", func(args []string) int { return runBot(name, args) }, []leaf{{"start", "Start the bot peer"}}))
	}
	for _, cmd := range out {
		markAliases(cmd)
	}
	return out
}

// inboxAliases are the human inbox's old subcommands, kept under inbox.
func inboxAliases() []*cobra.Command {
	cmds := []*cobra.Command{
		legacy("list [flags]", "List the human inbox", []string{"list"}, runInbox),
		legacy("show ITEM_ID [--json]", "Show one item", []string{"show"}, runInbox),
		legacy("reply ITEM_ID TEXT", "Reply as the human", []string{"reply"}, runInbox),
	}
	for _, cmd := range cmds {
		markAliases(cmd)
	}
	return cmds
}
