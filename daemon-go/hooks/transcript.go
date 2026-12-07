package hooks

import (
	"bufio"
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
)

type transcriptTurn struct {
	Role, Text string
}

type toolCall struct {
	Name  string
	Input map[string]any
}

func readTranscript(path string) []map[string]any {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var entries []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16<<20)
	for scanner.Scan() {
		var entry map[string]any
		if json.Unmarshal(scanner.Bytes(), &entry) == nil {
			entries = append(entries, entry)
		}
	}
	return entries
}

func textContent(value any) string {
	switch content := value.(type) {
	case string:
		return content
	case []any:
		var parts []string
		for _, item := range content {
			switch block := item.(type) {
			case string:
				parts = append(parts, block)
			case map[string]any:
				switch stringValue(block, "type") {
				case "text":
					parts = append(parts, stringValue(block, "text"))
				case "tool_use":
					parts = append(parts, "[tool: "+firstNonempty(stringValue(block, "name"), "tool")+"]")
				case "tool_result":
					parts = append(parts, "[tool result]")
				}
			}
		}
		return strings.Join(parts, " ")
	case map[string]any:
		if stringValue(content, "type") == "text" {
			return stringValue(content, "text")
		}
	}
	return ""
}

func entryTurn(entry map[string]any) transcriptTurn {
	role := firstNonempty(stringValue(entry, "type"), stringValue(entry, "role"))
	content := entry["content"]
	if message, ok := entry["message"].(map[string]any); ok {
		role = firstNonempty(stringValue(message, "role"), role)
		content = message["content"]
	}
	if role != "user" && role != "assistant" {
		return transcriptTurn{}
	}
	text := textContent(content)
	if role == "user" {
		text = proto.StripRecall(text)
	}
	return transcriptTurn{Role: role, Text: cleanText(text)}
}

func lastTurn(path string) (user, assistant, turnID string, calls []toolCall) {
	return lastTurnIn(readTranscript(path))
}

// sessionTitles returns the latest names Claude Code recorded in a transcript:
// the session's own name (set with -n, /rename or a hook) and its AI-generated
// title.
func sessionTitles(entries []map[string]any) (custom, ai string) {
	for _, entry := range entries {
		switch stringValue(entry, "type") {
		case "custom-title":
			custom = firstNonempty(stringValue(entry, "customTitle"), custom)
		case "ai-title":
			ai = firstNonempty(stringValue(entry, "aiTitle"), ai)
		}
	}
	return custom, ai
}

func lastTurnIn(entries []map[string]any) (user, assistant, turnID string, calls []toolCall) {
	assistantHadText := false
	boundary := -1
	for i, entry := range entries {
		role := stringValue(entry, "type")
		var content any
		if message, ok := entry["message"].(map[string]any); ok {
			role = firstNonempty(stringValue(message, "role"), role)
			content = message["content"]
		}
		text := textOnlyContent(content)
		if role == "user" {
			text = proto.StripRecall(text)
		}
		turn := transcriptTurn{Role: role, Text: cleanText(text)}
		if turn.Role == "user" && turn.Text != "" {
			user, boundary = turn.Text, i
		}
		if turn.Role == "assistant" {
			assistantHadText = turn.Text != ""
			if turn.Text != "" {
				assistant = turn.Text
			}
		}
	}
	if !assistantHadText {
		assistant = ""
	}
	for _, entry := range entries[boundary+1:] {
		if stringValue(entry, "type") == "assistant" && turnID == "" {
			turnID = stringValue(entry, "uuid")
		}
		message, _ := entry["message"].(map[string]any)
		content, _ := message["content"].([]any)
		for _, raw := range content {
			item, _ := raw.(map[string]any)
			if stringValue(item, "type") != "tool_use" {
				continue
			}
			input, _ := item["input"].(map[string]any)
			calls = append(calls, toolCall{Name: stringValue(item, "name"), Input: input})
		}
	}
	if len(calls) == 0 {
		for i := len(entries) - 1; i >= 0; i-- {
			payload, _ := entries[i]["payload"].(map[string]any)
			if stringValue(payload, "type") == "message" && stringValue(payload, "role") == "user" {
				break
			}
			if stringValue(payload, "type") != "function_call" {
				continue
			}
			var input map[string]any
			switch args := payload["arguments"].(type) {
			case string:
				_ = json.Unmarshal([]byte(args), &input)
			case map[string]any:
				input = args
			}
			calls = append([]toolCall{{Name: stringValue(payload, "name"), Input: input}}, calls...)
		}
	}
	return
}

func textOnlyContent(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	items, _ := value.([]any)
	var parts []string
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if stringValue(item, "type") == "text" {
			parts = append(parts, stringValue(item, "text"))
		}
	}
	return strings.Join(parts, " ")
}

func cleanText(value string) string {
	return strings.TrimSpace(regexp.MustCompile(`\s+`).ReplaceAllString(value, " "))
}
