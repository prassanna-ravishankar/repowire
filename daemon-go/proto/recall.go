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

// StripRecall removes recall blocks from a user turn of a runtime transcript.
// A peer cannot forge one: its body is escaped inside <peer-message>, so a
// literal tag from a peer arrives as &lt;repowire-recall&gt; and stays.
func StripRecall(text string) string {
	if !strings.Contains(text, recallOpen) {
		return text
	}
	return strings.TrimSpace(recallBlockRE.ReplaceAllString(text, ""))
}
