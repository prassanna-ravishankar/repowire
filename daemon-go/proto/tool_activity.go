package proto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	MCPProfile     = "codex-mcp-v1"
	DynamicProfile = "codex-dynamic-v1"
	ToolLabelLimit = 128
)

// ToolObservation contains labels and lifecycle facts ONLY. No argument, result,
// error body, environment, resource, media or arbitrary JSON field is admitted.
type ToolObservation struct {
	Type               FrameType `json:"type"`
	Profile            string    `json:"profile"`
	RuntimeSessionID   string    `json:"runtime_session_id"`
	TurnID             string    `json:"turn_id"`
	ItemID             string    `json:"item_id"`
	Phase              string    `json:"phase"`
	Status             string    `json:"status"`
	Server             *string   `json:"server"`
	Namespace          *string   `json:"namespace"`
	Tool               string    `json:"tool"`
	LabelsLimited      bool      `json:"labels_limited"`
	Success            *bool     `json:"success"`
	ErrorPresent       *bool     `json:"error_present"`
	SourceInconsistent bool      `json:"source_inconsistent"`
	InputOmitted       bool      `json:"input_omitted"`
	ResultTextOmitted  bool      `json:"result_text_omitted"`
	ErrorTextOmitted   bool      `json:"error_text_omitted"`
}

func (o ToolObservation) ExpectedSourceInconsistent() bool {
	if o.Phase == "started" {
		return o.Success != nil || (o.ErrorPresent != nil && *o.ErrorPresent)
	}
	if o.Profile == MCPProfile {
		return o.Status == "completed" && o.ErrorPresent != nil && *o.ErrorPresent
	}
	return o.Success != nil && ((o.Status == "completed" && !*o.Success) || (o.Status == "failed" && *o.Success))
}
func (o ToolObservation) Validate() error {
	if o.Type != FrameActivity || (o.Profile != MCPProfile && o.Profile != DynamicProfile) {
		return errors.New("unsupported tool profile")
	}
	for _, id := range []string{o.RuntimeSessionID, o.TurnID, o.ItemID} {
		if id == "" || len(id) > 128 || !utf8.ValidString(id) || strings.ContainsAny(id, "\r\n\x00") {
			return errors.New("tool identity")
		}
	}
	if !validToolLabel(o.Tool) || o.Tool == "" || (o.Server != nil && !validToolLabel(*o.Server)) || (o.Namespace != nil && !validToolLabel(*o.Namespace)) {
		return errors.New("tool label")
	}
	if o.Profile == MCPProfile {
		if o.Server == nil || *o.Server == "" || o.Namespace != nil || o.Success != nil {
			return errors.New("mcp fields")
		}
	} else if o.Server != nil || o.ErrorPresent != nil {
		return errors.New("dynamic fields")
	}
	if !o.InputOmitted || !o.ResultTextOmitted || !o.ErrorTextOmitted || o.SourceInconsistent != o.ExpectedSourceInconsistent() {
		return errors.New("tool omission or consistency")
	}
	if o.Phase == "started" && o.Status == "inProgress" {
		return nil
	}
	if o.Phase == "completed" && (o.Status == "completed" || o.Status == "failed") {
		return nil
	}
	return errors.New("tool lifecycle")
}
func validToolLabel(s string) bool {
	if len(s) > ToolLabelLimit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}
func BoundToolLabel(s string) (string, bool) {
	// Inspect only the display prefix, not a potentially huge provider label.
	// Uninspected suffix is omitted/limited, never serialized or interpreted.
	limited := len(s) > ToolLabelLimit
	if limited {
		end := ToolLabelLimit
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end]
	}
	if !utf8.ValidString(s) {
		return "", true
	}
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			limited = true
			return ' '
		}
		return r
	}, s)
	return strings.Clone(s), limited
}

func DecodeToolObservation(raw []byte) (ToolObservation, error) {
	var o ToolObservation
	if len(raw) > ActivityLimit || !utf8.Valid(raw) {
		return o, errors.New("tool bounds")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&o) != nil || d.Decode(new(any)) != io.EOF {
		return o, errors.New("tool shape")
	}
	// Required nullable facts must be explicit. Missing/malformed cannot silently
	// become false. Reject duplicate top-level fields rather than last-key wins.
	fields := map[string]json.RawMessage{}
	d = json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return o, errors.New("tool fields")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return o, errors.New("tool fields")
		}
		name, ok := key.(string)
		if _, duplicate := fields[name]; !ok || duplicate {
			return o, errors.New("duplicate tool field")
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return o, errors.New("tool field")
		}
		fields[name] = value
	}
	for _, name := range []string{"type", "profile", "runtime_session_id", "turn_id", "item_id", "phase", "status", "server", "namespace", "tool", "labels_limited", "success", "error_present", "source_inconsistent", "input_omitted", "result_text_omitted", "error_text_omitted"} {
		if _, present := fields[name]; !present {
			return o, errors.New("missing tool field")
		}
	}
	if len(fields) != 17 {
		return o, errors.New("unknown tool field")
	}
	for _, name := range []string{"labels_limited", "source_inconsistent", "input_omitted", "result_text_omitted", "error_text_omitted"} {
		value := string(bytes.TrimSpace(fields[name]))
		if value != "true" && value != "false" {
			return o, errors.New("tool boolean")
		}
	}
	if err := o.Validate(); err != nil {
		return o, err
	}
	return o, nil
}
func (o ToolObservation) Kind() string {
	if o.Profile == MCPProfile {
		return "mcp"
	}
	return "dynamic"
}
func (o ToolObservation) RuntimeID() string { return o.RuntimeSessionID }
func (o ToolObservation) PhaseName() string { return o.Phase }
func (o ToolObservation) SubjectID(machine, session string) string {
	return "tool-" + activityID("runtime-tool-v1", o.Kind(), machine, session, o.Profile, o.RuntimeSessionID, o.TurnID, o.ItemID)
}
func (o ToolObservation) EventID(machine, session string) string {
	return "act-" + activityID("runtime-observation-v1", o.SubjectID(machine, session), o.Phase)
}
func (o ToolObservation) StartedEventID(machine, session string) string {
	o.Phase = "started"
	return o.EventID(machine, session)
}
func (o ToolObservation) State() CommandState {
	s := CommandState{Lifecycle: "running", Outcome: "unknown"}
	if o.Phase != "completed" {
		return s
	}
	s.Lifecycle = "ended"
	if o.SourceInconsistent {
		return s
	}
	if o.Status == "failed" {
		s.Outcome = "failed"
	} else if o.Profile == DynamicProfile && o.Success != nil && *o.Success {
		s.Outcome = "succeeded"
	}
	return s
}

// ToolEvidence is reducer truth over retained observations, not a new wire field.
// Contradictory source facts remain sticky without pretending they are journal
// conflicts. A later consistent end cannot erase an earlier inconsistent start.
type ToolEvidence struct {
	State              CommandState
	SourceInconsistent bool
}

func MergeToolEvidence(prior, next ToolEvidence) ToolEvidence {
	result := ToolEvidence{State: MergeCommandState(prior.State, next.State), SourceInconsistent: prior.SourceInconsistent || next.SourceInconsistent}
	if result.SourceInconsistent {
		result.State.Outcome = "unknown"
	}
	return result
}

// ActivityObservation is a sealed reviewed-schema union, not a plugin registry or raw
// JSON escape hatch. The existing command schema/serialized values are unchanged.
type ActivityObservation interface {
	activityObservation()
	Kind() string
	RuntimeID() string
	PhaseName() string
	NativeTurnID() string
	SubjectID(string, string) string
	EventID(string, string) string
	StartedEventID(string, string) string
	State() CommandState
}

func (CommandObservation) activityObservation() {}
func (ToolObservation) activityObservation()    {}
func (CommandObservation) Kind() string         { return "command" }
func (o CommandObservation) RuntimeID() string  { return o.RuntimeSessionID }
func (o CommandObservation) PhaseName() string  { return o.Phase }
func (o CommandObservation) StartedEventID(machine, session string) string {
	o.Phase = "started"
	return o.EventID(machine, session)
}
func DecodeActivityObservation(raw []byte) (ActivityObservation, error) {
	if len(raw) > ActivityLimit {
		return nil, errors.New("activity bounds")
	}
	var header struct {
		Profile string `json:"profile"`
	}
	if json.Unmarshal(raw, &header) != nil {
		return nil, errors.New("activity profile")
	}
	switch header.Profile {
	case CommandProfile:
		return DecodeCommandObservation(raw)
	case MCPProfile, DynamicProfile:
		return DecodeToolObservation(raw)
	case MCPResultProfile, DynamicResultProfile:
		return DecodeToolResultObservation(raw)
	default:
		return nil, errors.New("unsupported activity profile")
	}
}

func (o ToolObservation) NativeTurnID() string    { return o.TurnID }
func (o CommandObservation) NativeTurnID() string { return o.TurnID }
