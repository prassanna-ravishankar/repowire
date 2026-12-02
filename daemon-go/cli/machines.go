package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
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
		fmt.Printf("home is now %s\n", a.pos[1])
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
		fmt.Println("no machines")
		return 0
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MACHINE\tHOME\tKIND\tBACKENDS\tCAN\tVERSION")
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		id := stringValue(row, "id")
		if row["self"] == true {
			id += " (this one)"
		}
		home := ""
		if row["home"] == true {
			home = "home"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", id, home, stringValue(row, "kind"), strings.Join(stringList(row["backends"]), ","), strings.Join(flagNames(row["capabilities"]), ","), stringValue(row, "version"))
	}
	_ = w.Flush()
	if home := stringValue(result, "home_id"); home != "" && !anyHome(rows) {
		// The human-facing sentence the web and the app show.
		fmt.Printf("\nYour home computer, %s, is offline. Your inbox and messages wait there until it is back; `repowire machines home MACHINE_ID` moves home.\n", home)
	}
	if why := stringValue(result, "relay_error"); why != "" {
		fmt.Printf("\nthe relay is not answering (%s): only this machine is listed\n", why)
	}
	return 0
}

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
