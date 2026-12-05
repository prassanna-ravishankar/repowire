package proto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	MCPResultProfile       = "codex-mcp-v2"
	DynamicResultProfile   = "codex-dynamic-v2"
	ResultObservationLimit = 20 << 10
	ResultAtomLimit        = 4 << 10
	ResultTextLimit        = 16 << 10
	ResultScanLimit        = 32
	ResultAtomCount        = 8
	ResultEntryLimit       = 8388608
	ResultNotCapturedStart = "not_captured_start"
	ResultOmittedOutcome   = "omitted_outcome"
	ResultNotProvided      = "not_provided"
	ResultUnavailable      = "unavailable"
	ResultAvailable        = "available"
)

type ResultTextAtom struct {
	EntryIndex int    `json:"entry_index"`
	Text       string `json:"text"`
	Limited    bool   `json:"limited"`
}

// Counts describe source ENTRIES and eligible TEXT in the scanned prefix only.
// Eligibility of the unscanned tail is unknown; no total-text count exists.
type ToolResultPreview struct {
	Availability              string           `json:"availability"`
	SourceIssue               *string          `json:"source_issue"`
	EntriesTotal              *int             `json:"entries_total"`
	EntriesScanned            int              `json:"entries_scanned"`
	EntriesUnscanned          *int             `json:"entries_unscanned"`
	TextSeenScanned           int              `json:"text_seen_scanned"`
	TextOmittedScanned        int              `json:"text_omitted_scanned"`
	UnsupportedEntriesScanned int              `json:"unsupported_entries_scanned"`
	Atoms                     []ResultTextAtom `json:"atoms"`
	ScanLimited               bool             `json:"scan_limited"`
	Limited                   bool             `json:"limited"`
}

func EmptyToolResultPreview(availability string, issue *string) ToolResultPreview {
	p := ToolResultPreview{Availability: availability, SourceIssue: issue, Atoms: []ResultTextAtom{}}
	p.RecomputeLimited()
	return p
}
func (p *ToolResultPreview) RecomputeLimited() {
	p.Limited = p.Availability == ResultUnavailable || p.Availability == ResultOmittedOutcome || p.ScanLimited || p.UnsupportedEntriesScanned > 0 || p.TextOmittedScanned > 0
	for _, a := range p.Atoms {
		p.Limited = p.Limited || a.Limited
	}
}
func ResultEndEligible(m ToolObservation) bool {
	if m.Phase != "completed" || m.Status != "completed" || m.SourceInconsistent {
		return false
	}
	if m.Profile == MCPProfile {
		return m.ErrorPresent != nil && !*m.ErrorPresent
	}
	return m.Profile == DynamicProfile && m.Success != nil && *m.Success
}
func (p ToolResultPreview) validate(m ToolObservation) error {
	bad := func() error { return errors.New("result preview") }
	if p.Atoms == nil || len(p.Atoms) > ResultAtomCount {
		return bad()
	}
	if m.Phase == "started" {
		if p.Availability != ResultNotCapturedStart {
			return bad()
		}
	} else if !ResultEndEligible(m) {
		if p.Availability != ResultOmittedOutcome {
			return bad()
		}
	} else if p.Availability != ResultAvailable && p.Availability != ResultNotProvided && p.Availability != ResultUnavailable {
		return bad()
	}
	if p.Availability == ResultAvailable {
		if p.SourceIssue != nil || p.EntriesTotal == nil || *p.EntriesTotal < 0 || *p.EntriesTotal > ResultEntryLimit {
			return bad()
		}
		scanned := min(*p.EntriesTotal, ResultScanLimit)
		if p.EntriesScanned != scanned || p.EntriesUnscanned == nil || *p.EntriesUnscanned != *p.EntriesTotal-scanned || p.ScanLimited != (*p.EntriesUnscanned > 0) {
			return bad()
		}
		if p.TextSeenScanned < len(p.Atoms) || p.TextSeenScanned > scanned || p.TextOmittedScanned != p.TextSeenScanned-len(p.Atoms) || p.UnsupportedEntriesScanned != scanned-p.TextSeenScanned {
			return bad()
		}
		prior, bodyBytes := -1, 0
		for _, a := range p.Atoms {
			if a.EntryIndex <= prior || a.EntryIndex < 0 || a.EntryIndex >= scanned || len(a.Text) > ResultAtomLimit || !utf8.ValidString(a.Text) {
				return bad()
			}
			prior = a.EntryIndex
			bodyBytes += len(a.Text)
		}
		if bodyBytes > ResultTextLimit {
			return bad()
		}
	} else {
		if p.EntriesTotal != nil || p.EntriesUnscanned != nil || p.EntriesScanned != 0 || p.TextSeenScanned != 0 || p.TextOmittedScanned != 0 || p.UnsupportedEntriesScanned != 0 || len(p.Atoms) != 0 || p.ScanLimited {
			return bad()
		}
		if p.Availability == ResultUnavailable {
			if p.SourceIssue == nil || (*p.SourceIssue != "missing" && *p.SourceIssue != "malformed") {
				return bad()
			}
		} else if p.SourceIssue != nil {
			return bad()
		}
	}
	expected := p
	expected.RecomputeLimited()
	if expected.Limited != p.Limited {
		return bad()
	}
	return nil
}

// A new closed schema: metadata-v1 retains its literal omission fields and IDs.
// Preview text is sensitive plaintext, not redacted, executable or result authority.
type ToolResultObservation struct {
	Type               FrameType         `json:"type"`
	Profile            string            `json:"profile"`
	RuntimeSessionID   string            `json:"runtime_session_id"`
	TurnID             string            `json:"turn_id"`
	ItemID             string            `json:"item_id"`
	Phase              string            `json:"phase"`
	Status             string            `json:"status"`
	Server             *string           `json:"server"`
	Namespace          *string           `json:"namespace"`
	Tool               string            `json:"tool"`
	LabelsLimited      bool              `json:"labels_limited"`
	Success            *bool             `json:"success"`
	ErrorPresent       *bool             `json:"error_present"`
	SourceInconsistent bool              `json:"source_inconsistent"`
	InputOmitted       bool              `json:"input_omitted"`
	ResultPreview      ToolResultPreview `json:"result_preview"`
	ErrorTextOmitted   bool              `json:"error_text_omitted"`
}

func (o ToolResultObservation) metadata() ToolObservation {
	profile := ""
	switch o.Profile {
	case MCPResultProfile:
		profile = MCPProfile
	case DynamicResultProfile:
		profile = DynamicProfile
	}
	return ToolObservation{Type: o.Type, Profile: profile, RuntimeSessionID: o.RuntimeSessionID, TurnID: o.TurnID, ItemID: o.ItemID, Phase: o.Phase, Status: o.Status, Server: o.Server, Namespace: o.Namespace, Tool: o.Tool, LabelsLimited: o.LabelsLimited, Success: o.Success, ErrorPresent: o.ErrorPresent, SourceInconsistent: o.SourceInconsistent, InputOmitted: o.InputOmitted, ResultTextOmitted: true, ErrorTextOmitted: o.ErrorTextOmitted}
}
func NewToolResultObservation(m ToolObservation, p ToolResultPreview) (ToolResultObservation, bool) {
	if m.Validate() != nil {
		return ToolResultObservation{}, false
	}
	profile := MCPResultProfile
	if m.Profile == DynamicProfile {
		profile = DynamicResultProfile
	}
	o := ToolResultObservation{Type: m.Type, Profile: profile, RuntimeSessionID: m.RuntimeSessionID, TurnID: m.TurnID, ItemID: m.ItemID, Phase: m.Phase, Status: m.Status, Server: m.Server, Namespace: m.Namespace, Tool: m.Tool, LabelsLimited: m.LabelsLimited, Success: m.Success, ErrorPresent: m.ErrorPresent, SourceInconsistent: m.SourceInconsistent, InputOmitted: m.InputOmitted, ResultPreview: p, ErrorTextOmitted: m.ErrorTextOmitted}
	if o.validateFields() != nil {
		return o, false
	}
	return BoundToolResultEnvelope(o)
}
func (o ToolResultObservation) validateFields() error {
	m := o.metadata()
	if err := m.Validate(); err != nil {
		return err
	}
	return o.ResultPreview.validate(m)
}
func (o ToolResultObservation) Validate() error {
	if err := o.validateFields(); err != nil {
		return err
	}
	raw, err := json.Marshal(o)
	// wsjson.Write uses json.Encoder.Encode and appends a newline.
	if err != nil || len(raw)+1 > ResultObservationLimit {
		return errors.New("result encoded bounds")
	}
	return nil
}
func BoundResultText(s string, n int) (string, bool) {
	n = max(0, n)
	limited := len(s) > n
	if limited {
		end := n
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end]
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
		limited = true
		if len(s) > n {
			end := n
			for end > 0 && !utf8.RuneStart(s[end]) {
				end--
			}
			s = s[:end]
		}
	}
	// Do not pin an unselected multi-megabyte suffix in the one-frame queue.
	return strings.Clone(s), limited
}
func BoundToolResultEnvelope(o ToolResultObservation) (ToolResultObservation, bool) {
	o.ResultPreview.Atoms = append([]ResultTextAtom{}, o.ResultPreview.Atoms...)
	for {
		raw, err := json.Marshal(o)
		if err != nil {
			return o, false
		}
		if len(raw)+1 <= ResultObservationLimit {
			return o, o.Validate() == nil
		}
		index := -1
		for n := len(o.ResultPreview.Atoms) - 1; n >= 0; n-- {
			if o.ResultPreview.Atoms[n].Text != "" {
				index = n
				break
			}
		}
		if index < 0 {
			return o, false
		}
		atom := &o.ResultPreview.Atoms[index]
		atom.Text, _ = BoundResultText(atom.Text, len(atom.Text)/2)
		atom.Limited = true
		if atom.Text == "" {
			o.ResultPreview.Atoms = append(o.ResultPreview.Atoms[:index], o.ResultPreview.Atoms[index+1:]...)
			o.ResultPreview.TextOmittedScanned = o.ResultPreview.TextSeenScanned - len(o.ResultPreview.Atoms)
		}
		o.ResultPreview.RecomputeLimited()
	}
}

// Read only these fixed schemas. JSON null-vs-absent, duplicate keys, case aliases
// and integer spellings are validated before any journal data can be produced.
func resultObject(raw []byte, names []string, bools []string, ints []string, nullableInts []string) (map[string]json.RawMessage, error) {
	bad := func() (map[string]json.RawMessage, error) { return nil, errors.New("result fields") }
	fields := map[string]json.RawMessage{}
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return bad()
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return bad()
		}
		name, ok := key.(string)
		if !ok {
			return bad()
		}
		if _, seen := fields[name]; seen {
			return bad()
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return bad()
		}
		fields[name] = value
	}
	if _, err = d.Token(); err != nil || d.Decode(new(any)) != io.EOF || len(fields) != len(names) {
		return bad()
	}
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return bad()
		}
	}
	for _, name := range bools {
		v := string(bytes.TrimSpace(fields[name]))
		if v != "true" && v != "false" {
			return bad()
		}
	}
	for _, group := range []struct {
		keys     []string
		nullable bool
	}{{ints, false}, {nullableInts, true}} {
		for _, name := range group.keys {
			v := string(bytes.TrimSpace(fields[name]))
			if group.nullable && v == "null" {
				continue
			}
			if v == "" || (len(v) > 1 && v[0] == '0') {
				return bad()
			}
			for _, c := range []byte(v) {
				if c < '0' || c > '9' {
					return bad()
				}
			}
			n, err := strconv.Atoi(v)
			if err != nil || n > ResultEntryLimit {
				return bad()
			}
		}
	}
	return fields, nil
}
func DecodeToolResultObservation(raw []byte) (ToolResultObservation, error) {
	var o ToolResultObservation
	if len(raw) > ResultObservationLimit || !utf8.Valid(raw) {
		return o, errors.New("result bounds")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&o) != nil || d.Decode(new(any)) != io.EOF {
		return o, errors.New("result shape")
	}
	frameKeys := []string{"type", "profile", "runtime_session_id", "turn_id", "item_id", "phase", "status", "server", "namespace", "tool", "labels_limited", "success", "error_present", "source_inconsistent", "input_omitted", "result_preview", "error_text_omitted"}
	frame, err := resultObject(raw, frameKeys, []string{"labels_limited", "source_inconsistent", "input_omitted", "error_text_omitted"}, nil, nil)
	if err != nil {
		return o, err
	}
	previewKeys := []string{"availability", "source_issue", "entries_total", "entries_scanned", "entries_unscanned", "text_seen_scanned", "text_omitted_scanned", "unsupported_entries_scanned", "atoms", "scan_limited", "limited"}
	preview, err := resultObject(frame["result_preview"], previewKeys, []string{"scan_limited", "limited"}, []string{"entries_scanned", "text_seen_scanned", "text_omitted_scanned", "unsupported_entries_scanned"}, []string{"entries_total", "entries_unscanned"})
	if err != nil {
		return o, err
	}
	if value := bytes.TrimSpace(preview["atoms"]); len(value) == 0 || value[0] != '[' {
		return o, errors.New("result atoms")
	}
	var atoms []json.RawMessage
	if json.Unmarshal(preview["atoms"], &atoms) != nil || len(atoms) > ResultAtomCount {
		return o, errors.New("result atoms")
	}
	for _, rawAtom := range atoms {
		atom, err := resultObject(rawAtom, []string{"entry_index", "text", "limited"}, []string{"limited"}, []string{"entry_index"}, nil)
		if err != nil {
			return o, err
		}
		text := bytes.TrimSpace(atom["text"])
		if len(text) == 0 || text[0] != '"' {
			return o, errors.New("result text")
		}
	}
	if err := o.Validate(); err != nil {
		return o, err
	}
	return o, nil
}
func (ToolResultObservation) activityObservation()   {}
func (o ToolResultObservation) Kind() string         { return o.metadata().Kind() }
func (o ToolResultObservation) RuntimeID() string    { return o.RuntimeSessionID }
func (o ToolResultObservation) PhaseName() string    { return o.Phase }
func (o ToolResultObservation) NativeTurnID() string { return o.TurnID }
func (o ToolResultObservation) State() CommandState  { return o.metadata().State() }
func (o ToolResultObservation) SubjectID(machine, session string) string {
	return "tool-" + activityID("runtime-tool-v1", o.Kind(), machine, session, o.Profile, o.RuntimeSessionID, o.TurnID, o.ItemID)
}
func (o ToolResultObservation) EventID(machine, session string) string {
	return "act-" + activityID("runtime-observation-v1", o.SubjectID(machine, session), o.Phase)
}
func (o ToolResultObservation) StartedEventID(machine, session string) string {
	o.Phase = "started"
	return o.EventID(machine, session)
}
