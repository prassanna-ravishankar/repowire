package codexbridge

import "github.com/repowire/repowire/daemon-go/proto"

// No history/request fetch: only selected future live result text on an eligible
// ENDING observation. Text can contain secrets/JSON; this is NOT redaction.
func mapToolResultObservation(runtime, turn string, item map[string]any, phase string) (proto.ToolResultObservation, bool) {
	metadata, ok := mapToolObservation(runtime, turn, item, phase)
	if !ok {
		return proto.ToolResultObservation{}, false
	}
	return proto.NewToolResultObservation(metadata, toolResultPreview(metadata, item))
}
func toolResultPreview(m proto.ToolObservation, item map[string]any) proto.ToolResultPreview {
	empty := func(availability, issue string) proto.ToolResultPreview {
		var ptr *string
		if issue != "" {
			ptr = &issue
		}
		return proto.EmptyToolResultPreview(availability, ptr)
	}
	if m.Phase == "started" {
		return empty(proto.ResultNotCapturedStart, "")
	}
	if !proto.ResultEndEligible(m) {
		return empty(proto.ResultOmittedOutcome, "")
	}
	key := "contentItems"
	if m.Kind() == "mcp" {
		key = "result"
	}
	value, present := item[key]
	if !present {
		return empty(proto.ResultUnavailable, "missing")
	}
	if value == nil {
		return empty(proto.ResultNotProvided, "")
	}
	if m.Kind() == "mcp" {
		result, ok := value.(map[string]any)
		if !ok {
			return empty(proto.ResultUnavailable, "malformed")
		}
		value, present = result["content"]
		if !present {
			return empty(proto.ResultUnavailable, "missing")
		}
	}
	entries, ok := value.([]any)
	if !ok || len(entries) > proto.ResultEntryLimit {
		return empty(proto.ResultUnavailable, "malformed")
	}
	total := len(entries)
	scanned := min(total, proto.ResultScanLimit)
	unscanned := total - scanned
	p := proto.ToolResultPreview{Availability: proto.ResultAvailable, EntriesTotal: &total, EntriesScanned: scanned, EntriesUnscanned: &unscanned, Atoms: []proto.ResultTextAtom{}, ScanLimited: unscanned > 0}
	remaining, stopped := proto.ResultTextLimit, false
	for n := 0; n < scanned; n++ {
		entry, ok := entries[n].(map[string]any)
		if !ok {
			continue
		}
		requiredType := "inputText"
		if m.Kind() == "mcp" {
			requiredType = "text"
		}
		if stringValue(entry, "type") != requiredType {
			continue
		}
		text, ok := entry["text"].(string)
		if !ok {
			continue
		}
		p.TextSeenScanned++
		if len(p.Atoms) >= proto.ResultAtomCount || stopped {
			continue
		}
		prefix, limited := proto.BoundResultText(text, min(proto.ResultAtomLimit, remaining))
		p.Atoms = append(p.Atoms, proto.ResultTextAtom{EntryIndex: n, Text: prefix, Limited: limited})
		remaining -= len(prefix)
		stopped = remaining == 0
	}
	p.TextOmittedScanned = p.TextSeenScanned - len(p.Atoms)
	p.UnsupportedEntriesScanned = p.EntriesScanned - p.TextSeenScanned
	p.RecomputeLimited()
	return p
}
