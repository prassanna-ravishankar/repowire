package hub

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The agent tool surface is ten tools: send, reply, forward, wait, inbox,
// read, peers, spawn, stop and describe. Every other tool is a legacy name,
// served for one release so a session started before an update keeps
// working: never listed by tools/list (the list is what costs an agent
// context), still callable, and each result ends with a line saying what to
// use instead. The release after next deletes this table and the tools only
// it keeps alive.
var legacyTools = map[string]string{
	"notify_peer":         "notify_peer is now send.",
	"broadcast":           `broadcast is now send with to="*".`,
	"ask":                 "ask is now send with expect_reply=true, then wait.",
	"ask_many":            "ask_many is now send to several peers with expect_reply=true.",
	"ask_many_result":     "ask_many_result is now wait.",
	"wait_on_ack":         "wait_on_ack is now wait.",
	"ack":                 "ack is now reply.",
	"answer":              "answer is now reply with option_id.",
	"decline":             "decline is now reply with the reason.",
	"delegate":            "delegate is now forward.",
	"list_messages":       "list_messages is now inbox.",
	"read_message":        "read_message is now read.",
	"list_peers":          "list_peers is now peers.",
	"whoami":              "whoami is now peers: its first line is you.",
	"list_machines":       "list_machines is leaving the agent tools: peers lists agents on other machines as name@machine, and `repowire machines` lists the machines.",
	"orchestrator_status": "orchestrator_status is now peers: the orchestrator is the row with role orchestrator.",
	"spawn_peer":          "spawn_peer is now spawn.",
	"kill_peer":           "kill_peer is now stop.",
	"set_description":     "set_description is now describe.",
	"restart_peer":        "restart_peer is leaving the agent tools: use `repowire peers restart`.",

	"schedule_create": scheduleLeaving,
	"schedule_cron":   scheduleLeaving,
	"schedule_self":   scheduleLeaving,
	"schedule_list":   scheduleLeaving,
	"schedule_delete": scheduleLeaving,

	"job_create": jobsLeaving,
	"job_list":   jobsLeaving,
	"job_runs":   jobsLeaving,
	"job_status": jobsLeaving,
	"job_show":   jobsLeaving,
	"job_update": jobsLeaving,
	"job_result": jobsLeaving,
	"job_cancel": jobsLeaving,

	"share_session":        "share_session is leaving the agent tools: use `repowire advanced share`.",
	"revoke_share":         "revoke_share is leaving the agent tools: use `repowire advanced share`.",
	"wire_query":           "wire_query is leaving the agent tools: use `repowire advanced wire ls`.",
	"wire_show":            "wire_show is leaving the agent tools: use `repowire advanced wire show`.",
	"set_wire_visibility":  "set_wire_visibility is leaving the agent tools: use `repowire advanced wire visibility`.",
	"cancel_ask":           "cancel_ask is leaving the agent tools: use `repowire advanced wire cancel`.",
	"nudge":                "nudge is leaving the agent tools: use `repowire advanced wire nudge`.",
	"reassign":             "reassign is leaving the agent tools: use forward, or `repowire advanced wire reassign`.",
	"review_queue":         "review_queue is leaving the agent tools.",
	"mark_reviewed":        "mark_reviewed is leaving the agent tools.",
	"set_message_delivery": "set_message_delivery is leaving the agent tools: delivery is set at setup or spawn.",
}

const (
	scheduleLeaving = "Schedules are leaving the agent tools: use your runtime's scheduler or `repowire advanced schedule`."
	jobsLeaving     = "Jobs are leaving the agent tools: use `repowire advanced jobs`."
)

// legacyToolNames hides the legacy names from tools/list and adds the
// replacement line to each of their results, as a block of its own.
func legacyToolNames(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if err != nil {
			return res, err
		}
		switch r := res.(type) {
		case *mcp.ListToolsResult:
			tools := r.Tools[:0:0]
			for _, t := range r.Tools {
				if _, legacy := legacyTools[t.Name]; !legacy {
					tools = append(tools, t)
				}
			}
			r.Tools = tools
		case *mcp.CallToolResult:
			call, _ := req.(*mcp.CallToolRequest)
			if call == nil || call.Params == nil {
				break
			}
			if line, legacy := legacyTools[call.Params.Name]; legacy {
				appendLine(r, line)
			}
		}
		return res, err
	}
}

// appendLine adds line to a result as its own text block, so a result that
// is JSON still parses.
func appendLine(r *mcp.CallToolResult, line string) {
	r.Content = append(r.Content, &mcp.TextContent{Text: line})
}
