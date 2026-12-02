package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// repowire machines: the owner's machines (rfcs/machines.md), and the one
// action on them, choosing the home machine.
func runMachines(argv []string) int {
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	return machinesCommand(c, argv)
}

func machinesCommand(c *client, argv []string) int {
	a := parse(argv, "json")
	if len(a.pos) > 0 && a.pos[0] == "home" {
		if len(a.pos) != 2 {
			return usage("machines home MACHINE_ID")
		}
		if _, err := c.request(http.MethodPut, "/machines/home", map[string]any{"id": a.pos[1]}); err != nil {
			return fatal(err)
		}
		fmt.Printf("Home is now %s.\n", a.pos[1])
		return 0
	}
	if len(a.pos) > 0 && a.pos[0] != "list" {
		return usage("machines [list] [--json] | machines home MACHINE_ID")
	}
	result, err := c.request(http.MethodGet, "/machines", nil)
	if err != nil {
		return fatal(err)
	}
	if a.bool("json") {
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return 0
	}
	rows := anySlice(result["machines"])
	if len(rows) == 0 {
		fmt.Println("No machines.")
		return 0
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MACHINE\tHOME\tKIND\tBACKENDS\tCAN\tVERSION")
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		id := stringValue(row, "id")
		if row["self"] == true {
			id += " (this machine)"
		}
		home := ""
		if row["home"] == true {
			home = "home"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", id, home, stringValue(row, "kind"), strings.Join(stringList(row["backends"]), ","), strings.Join(flagNames(row["capabilities"]), ","), stringValue(row, "version"))
	}
	_ = w.Flush()
	if home := stringValue(result, "home_id"); home != "" && !anyHome(rows) {
		fmt.Printf("\n%s\n", proto.HomeOfflineHuman(home, seenAgo(stringValue(result, "home_seen_at"), time.Now())))
		fmt.Println("`repowire machines home MACHINE_ID` moves home.")
	}
	if stringValue(result, "relay_error") != "" {
		fmt.Println("\n" + relayNotAnswering)
	}
	return 0
}

// seenAgo says how long ago an RFC 3339 time was, in the CLI's short form
// ("just now", "5 min ago", "2 hr ago", "3 days ago"); empty when unknown.
func seenAgo(at string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return ""
	}
	switch d := now.Sub(t); {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hr ago", int(d/time.Hour))
	case d < 48*time.Hour:
		return "1 day ago"
	default:
		return fmt.Sprintf("%d days ago", int(d/(24*time.Hour)))
	}
}

// relayNotAnswering is the CLI's notice when the relay is configured but did
// not answer; the reason is in --json (relay_error), not the sentence.
const relayNotAnswering = "The relay isn't answering, so only this machine is listed."

func anyHome(rows []any) bool {
	for _, raw := range rows {
		if row, _ := raw.(map[string]any); row["home"] == true {
			return true
		}
	}
	return false
}

func stringList(value any) []string {
	var out []string
	for _, item := range anySlice(value) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func flagNames(value any) []string {
	flags, _ := value.(map[string]any)
	var out []string
	for name, on := range flags {
		if on == true {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
