package proto

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	FrameActivity FrameType = "activity_observation"
	ActivityEvent           = "runtime_activity"
	// CommandProfile is the stable normalizer contract, not the initialized
	// runtime version. Proven exact runtimes are documented by the bridge.
	CommandProfile = "codex-command-0.172.0-v1"
	ActivityLimit  = 24 << 10
	CommandLimit   = 4 << 10
	OutputLimit    = 16 << 10
)

// CommandObservation is an observer's bounded command fact, not permission or
// proof of execution. Ownership/authority is added by the connected daemon.
// Other activity families keep their own schemas; none are accepted here.
type CommandObservation struct {
	Type             FrameType `json:"type"`
	Profile          string    `json:"profile"`
	RuntimeSessionID string    `json:"runtime_session_id"`
	TurnID           string    `json:"turn_id"`
	ItemID           string    `json:"item_id"`
	Phase            string    `json:"phase"`
	Status           string    `json:"status"`
	Command          string    `json:"command"`
	Output           *string   `json:"output"`
	ExitCode         *int      `json:"exit_code"`
	CommandTruncated bool      `json:"command_truncated"`
	OutputTruncated  bool      `json:"output_truncated"`
}

func activityID(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_ = binary.Write(h, binary.BigEndian, uint32(len(p)))
		_, _ = h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (o CommandObservation) SubjectID(machine, session string) string {
	return "cmd-" + activityID("runtime-command-v1", machine, session, o.Profile, o.RuntimeSessionID, o.TurnID, o.ItemID)
}
func (o CommandObservation) EventID(machine, session string) string {
	return "act-" + activityID("runtime-observation-v1", o.SubjectID(machine, session), o.Phase)
}

func DecodeCommandObservation(raw []byte) (CommandObservation, error) {
	var o CommandObservation
	if len(raw) > ActivityLimit || !utf8.Valid(raw) {
		return o, errors.New("activity bounds")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&o); err != nil {
		return o, errors.New("activity shape")
	}
	if d.Decode(new(any)) != io.EOF {
		return o, errors.New("activity trailing data")
	}
	if err := o.Validate(); err != nil {
		return o, err
	}
	return o, nil
}
func (o CommandObservation) Validate() error {
	if o.Type != FrameActivity || o.Profile != CommandProfile {
		return errors.New("unsupported activity profile")
	}
	for _, id := range []string{o.RuntimeSessionID, o.TurnID, o.ItemID} {
		if id == "" || len(id) > 128 || !utf8.ValidString(id) || strings.ContainsAny(id, "\r\n\x00") {
			return errors.New("activity identity")
		}
	}
	if len(o.Command) > CommandLimit || !utf8.ValidString(o.Command) || (o.Output != nil && (len(*o.Output) > OutputLimit || !utf8.ValidString(*o.Output))) {
		return errors.New("activity preview bounds")
	}
	if o.Phase == "started" && o.Status == "inProgress" && o.Output == nil && o.ExitCode == nil {
		return nil
	}
	if o.Phase == "completed" && (o.Status == "completed" || o.Status == "failed" || o.Status == "declined") {
		return nil
	}
	return errors.New("activity lifecycle")
}

// BoundActivityText truncates UTF-8 safely; it does not promise secret removal.
func BoundActivityText(s string, n int) (string, bool) {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= n {
		return s, false
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s, true
}

// CommandState deliberately separates ended from succeeded. Freshness and
// coverage are always last-observed/partial; an open SSE is not current proof.
type CommandState struct {
	Lifecycle string `json:"lifecycle"`
	Outcome   string `json:"outcome"`
	Conflict  bool   `json:"conflict"`
}

func (o CommandObservation) State() CommandState {
	s := CommandState{Lifecycle: "running", Outcome: "unknown"}
	if o.Phase != "completed" {
		return s
	}
	s.Lifecycle = "ended"
	switch {
	case o.Status == "declined":
		s.Outcome = "declined"
	case o.Status == "failed" || (o.ExitCode != nil && *o.ExitCode != 0):
		s.Outcome = "failed"
	case o.Status == "completed" && o.ExitCode != nil && *o.ExitCode == 0:
		s.Outcome = "succeeded"
	}
	return s
}
func MergeCommandState(prior, next CommandState) CommandState {
	if prior.Conflict || next.Conflict {
		lifecycle := next.Lifecycle
		if prior.Lifecycle == "ended" {
			lifecycle = "ended"
		}
		return CommandState{Lifecycle: lifecycle, Outcome: "unknown", Conflict: true}
	}
	if prior.Lifecycle == "ended" && next.Lifecycle != "ended" {
		return prior
	}
	if prior.Lifecycle == "ended" && next.Lifecycle == "ended" && prior.Outcome != next.Outcome {
		return CommandState{Lifecycle: "ended", Outcome: "unknown", Conflict: true}
	}
	next.Conflict = next.Conflict || prior.Conflict
	if next.Conflict {
		next.Outcome = "unknown"
	}
	return next
}

// BoundCommandEnvelope accounts for JSON escaping too, preserving lifecycle
// metadata even when preview strings alone would exceed the wire budget.
func BoundCommandEnvelope(o CommandObservation) CommandObservation {
	for {
		raw, err := json.Marshal(o)
		if err == nil && len(raw) <= ActivityLimit {
			return o
		}
		if o.Output != nil && len(*o.Output) > 0 {
			s, _ := BoundActivityText(*o.Output, len(*o.Output)/2)
			o.Output = &s
			o.OutputTruncated = true
			continue
		}
		if len(o.Command) > 0 {
			o.Command, _ = BoundActivityText(o.Command, len(o.Command)/2)
			o.CommandTruncated = true
			continue
		}
		return o
	}
}
