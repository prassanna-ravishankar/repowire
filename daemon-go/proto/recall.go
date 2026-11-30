package proto

import (
	"html"
	"regexp"
	"strings"
)

// Recall is delivery context the daemon attaches to a message for an
// orchestrator (frame field "recall"). It is not part of the message: a
// renderer puts it after the envelope in a tagged block, and every view of a
// runtime transcript meant for the human strips that block again.
const (
	recallOpen  = "<repowire-recall>"
	recallClose = "</repowire-recall>"
)

var recallBlockRE = regexp.MustCompile(`(?s)\s*<repowire-recall>.*?</repowire-recall>`)

// RecallBlock renders a frame's recall after a delivered message, or "" when
// there is none. The content is escaped so it cannot close the block early.
func RecallBlock(recall string) string {
	recall = strings.TrimSpace(recall)
	if recall == "" {
		return ""
	}
	return "\n" + recallOpen + "\n" + html.EscapeString(recall) + "\n" + recallClose
}

// EscapeRecallTags escapes literal recall tags in text a renderer does not
// otherwise escape (an ACP prompt, a human's message), so only the daemon's
// own block can be stripped from a transcript.
func EscapeRecallTags(text string) string {
	if !strings.Contains(text, recallOpen) && !strings.Contains(text, recallClose) {
		return text
	}
	return strings.NewReplacer(recallOpen, html.EscapeString(recallOpen), recallClose, html.EscapeString(recallClose)).Replace(text)
}

// StripRecall removes recall blocks from a user turn of a runtime transcript.
// No sender can forge one: every renderer escapes the message text (a peer's
// body inside <peer-message>, anything else with EscapeRecallTags), so a
// literal tag in a message arrives as &lt;repowire-recall&gt; and stays.
func StripRecall(text string) string {
	if !strings.Contains(text, recallOpen) {
		return text
	}
	return strings.TrimSpace(recallBlockRE.ReplaceAllString(text, ""))
}
