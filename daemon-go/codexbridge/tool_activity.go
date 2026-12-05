package codexbridge

import "github.com/repowire/repowire/daemon-go/proto"

// Source: official rust-v0.174.0 (2d42293d...) and rust-v0.172.0
// (3d86e43b...) canonical TurnItem metadata contracts. Called ONLY by real live
// item notification dispatch; never thread/read, raw legacy events or requests.
func (b *Bridge) postToolObservation(params, item map[string]any, phase string, p *threadPeer, d *activityConnectionDiagnostics) {
	turn := stringValue(params, "turnId")
	p.mu.Lock()
	conn, active, sender := p.conn, p.activeTurn, p.commandSender
	p.mu.Unlock()
	if conn == nil || sender == nil || turn == "" {
		d.noteReason(diagMeshUnavailable)
		return
	}
	if phase == "started" && turn != active {
		d.noteReason(diagStartTurnMismatch)
		return
	}
	observation, ok := mapToolResultObservation(p.id, turn, item, phase)
	if !ok {
		d.noteReason(diagInvalidTool)
		return
	}
	if sender.offer(observation, d) {
		d.noteReason(diagQueueAccepted)
	} else {
		d.noteReason(diagQueueBusy)
	}
}

func mapToolObservation(runtime, turn string, item map[string]any, phase string) (proto.ToolObservation, bool) {
	o := proto.ToolObservation{Type: proto.FrameActivity, RuntimeSessionID: runtime, TurnID: turn, ItemID: stringValue(item, "id"), Phase: phase, Status: stringValue(item, "status"), InputOmitted: true, ResultTextOmitted: true, ErrorTextOmitted: true}
	label := func(value any, required bool) (*string, bool) {
		text, ok := value.(string)
		if !ok || (required && text == "") {
			return nil, false
		}
		bounded, limited := proto.BoundToolLabel(text)
		o.LabelsLimited = o.LabelsLimited || limited
		if required && bounded == "" {
			return nil, false
		}
		return &bounded, true
	}
	tool, ok := label(item["tool"], true)
	if !ok {
		return o, false
	}
	o.Tool = *tool
	switch stringValue(item, "type") {
	case "mcpToolCall":
		o.Profile = proto.MCPProfile
		server, ok := label(item["server"], true)
		if !ok {
			return o, false
		}
		o.Server = server
		if value, present := item["error"]; present {
			if value == nil {
				v := false
				o.ErrorPresent = &v
			} else if object, ok := value.(map[string]any); ok {
				if _, valid := object["message"].(string); valid {
					v := true
					o.ErrorPresent = &v
				}
			}
		}
	case "dynamicToolCall":
		o.Profile = proto.DynamicProfile
		if value := item["namespace"]; value != nil {
			namespace, ok := label(value, false)
			if !ok {
				return o, false
			}
			o.Namespace = namespace
		}
		if value, ok := item["success"].(bool); ok {
			o.Success = &value
		}
	default:
		return o, false
	}
	o.SourceInconsistent = o.ExpectedSourceInconsistent()
	if o.Validate() != nil {
		return o, false
	}
	return o, true
}
