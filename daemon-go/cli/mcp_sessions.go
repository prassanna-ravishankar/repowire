package cli

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/hub"
)

// mcpProxy is one running `repowire mcp` stdio proxy: a runtime session's
// MCP server, started when that runtime listed its tools.
type mcpProxy struct {
	started time.Time
	runtime string // "Claude Code", "Codex" or "other", from the parent process
}

// parseMCPProxies reads `ps -axo pid=,ppid=,lstart=,command=` and returns
// every `repowire mcp` process with the runtime that started it.
func parseMCPProxies(out string, loc *time.Location) []mcpProxy {
	type row struct {
		ppid    string
		started time.Time
		command string
	}
	rows := map[string]row{}
	var proxies []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		started, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(fields[2:7], " "), loc)
		if err != nil {
			continue
		}
		command := strings.Join(fields[7:], " ")
		rows[fields[0]] = row{ppid: fields[1], started: started, command: command}
		if len(fields) == 9 && filepath.Base(fields[7]) == "repowire" && fields[8] == "mcp" {
			proxies = append(proxies, fields[0])
		}
	}
	out2 := make([]mcpProxy, 0, len(proxies))
	for _, pid := range proxies {
		proxy := rows[pid]
		parent := strings.ToLower(filepath.Base(strings.Fields(rows[proxy.ppid].command + " ?")[0]))
		runtime := "other"
		switch {
		case strings.Contains(parent, "claude"):
			runtime = "Claude Code"
		case strings.Contains(parent, "codex"):
			runtime = "Codex"
		}
		out2 = append(out2, mcpProxy{started: proxy.started, runtime: runtime})
	}
	return out2
}

// staleListText reports which running sessions hold an older tool list than
// the one this build lists. daemon is /health's mcp_tools (nil from a daemon
// older than the record); own is this build's tool set hash.
func staleListText(daemon map[string]any, own string, proxies []mcpProxy) string {
	if len(proxies) == 0 {
		return "mcp sessions: none running"
	}
	if daemon == nil {
		return fmt.Sprintf("mcp sessions: %d running; the daemon does not report its tool set (it predates this check), so which hold an older list is unknown", len(proxies))
	}
	hash, _ := daemon["hash"].(string)
	since, _ := daemon["since"].(float64)
	stale := map[string]int{}
	cutoff := time.Unix(int64(since), 0)
	for _, p := range proxies {
		if hash != own || p.started.Before(cutoff) {
			stale[p.runtime]++
		}
	}
	if len(stale) == 0 {
		return fmt.Sprintf("mcp sessions: %d running, every one listed the current tools", len(proxies))
	}
	var parts []string
	if n := stale["Claude Code"]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d Claude Code (each refreshes on its first call to a removed tool)", n))
	}
	if n := stale["Codex"]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d Codex (each keeps the mesh through the repowire CLI until it restarts: quit it, wait a minute for its thread to close, then resume it)", n))
	}
	if n := stale["other"]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d other (restart each to load the new tools)", n))
	}
	if hash != own {
		return "warn: this build lists other tools than the running daemon; after a switch to it, these sessions hold an older list: " + strings.Join(parts, ", ")
	}
	return fmt.Sprintf("warn: mcp sessions that listed their tools before %s: %s", cutoff.Local().Format("2006-01-02 15:04"), strings.Join(parts, ", "))
}

// printStaleMCPSessions is doctor's count of sessions whose MCP client listed
// its tools before the daemon's current tool set. Best effort.
func printStaleMCPSessions() {
	c, err := newClient()
	if err != nil {
		return
	}
	health, err := c.request(http.MethodGet, "/health", nil)
	if err != nil {
		return
	}
	ps, err := exec.Command("ps", "-axo", "pid=,ppid=,lstart=,command=").Output()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := hub.AgentToolManifest(ctx)
	if err != nil {
		return
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	daemon, _ := health["mcp_tools"].(map[string]any)
	fmt.Println(staleListText(daemon, hub.ToolSetHash(names), parseMCPProxies(string(ps), time.Local)))
	if line := staleCallsText(daemon); line != "" {
		fmt.Println(line)
	}
}

// staleCallsText is doctor's line for the stale calls the daemon answered
// since it started (mcp_tools.stale_calls), by runtime; "" for none.
func staleCallsText(daemon map[string]any) string {
	calls, _ := daemon["stale_calls"].(map[string]any)
	var parts []string
	for _, rt := range []struct{ key, label string }{{"claude-code", "Claude Code"}, {"codex", "Codex"}, {"other", "other"}} {
		if n, _ := calls[rt.key].(float64); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", int(n), rt.label))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "mcp stale calls answered since the daemon started: " + strings.Join(parts, ", ")
}
