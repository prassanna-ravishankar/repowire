package proto

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func postSize(t *testing.T, post map[string]any) int {
	t.Helper()
	raw, err := json.Marshal(post)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}

func calls(n int) []map[string]string {
	out := make([]map[string]string, n)
	for i := range out {
		out[i] = map[string]string{"name": "Bash", "input": strings.Repeat("c", 70) + fmt.Sprint(i)}
	}
	return out
}

func TestBoundChatPostLeavesASmallPostAlone(t *testing.T) {
	post := map[string]any{"peer": "a", "role": "assistant", "text": "hi", "tool_calls": calls(3)}
	if got := BoundChatPost(post, ChatPostLimit); fmt.Sprint(got) != fmt.Sprint(post) || got["text_truncated"] != nil {
		t.Fatalf("got %v", got)
	}
}

func TestBoundChatPostCutsLongTurns(t *testing.T) {
	for name, text := range map[string]string{
		"assistant ascii": strings.Repeat("a", 2<<20),
		"escaped":         strings.Repeat("<", 2<<20), // 6 bytes each once encoded
		"multibyte":       strings.Repeat("é", 1<<20),
	} {
		for _, role := range []string{"user", "assistant"} {
			post := map[string]any{"peer": "a", "role": role, "turn_id": "t1", "text": text, "tool_calls": calls(10)}
			got := BoundChatPost(post, ChatPostLimit)
			if size := postSize(t, got); size > ChatPostLimit {
				t.Errorf("%s/%s: %d bytes", name, role, size)
			}
			kept, _ := got["text"].(string)
			if got["text_truncated"] != true || got["text_bytes"] != len(text) || !strings.HasPrefix(text, kept) || !utf8.ValidString(kept) {
				t.Errorf("%s/%s: marks %v %v, kept %d valid=%v", name, role, got["text_truncated"], got["text_bytes"], len(kept), utf8.ValidString(kept))
			}
			if got["tool_calls_omitted"] != nil || len(got["tool_calls"].([]any)) != 10 || got["turn_id"] != "t1" || got["role"] != role {
				t.Errorf("%s/%s: other fields %v", name, role, got)
			}
			// The cut is close to the room, not far under it.
			if size := postSize(t, got); size < ChatPostLimit-1024 {
				t.Errorf("%s/%s: cut to %d bytes, wasting room", name, role, size)
			}
		}
	}
}

func TestBoundChatPostKeepsTheToolCallsThatFit(t *testing.T) {
	post := map[string]any{"peer": "a", "role": "assistant", "text": "done", "tool_calls": calls(20000)}
	got := BoundChatPost(post, ChatPostLimit)
	if size := postSize(t, got); size > ChatPostLimit {
		t.Fatalf("%d bytes", size)
	}
	kept := got["tool_calls"].([]any)
	if got["text"] != "done" || got["text_truncated"] != nil || len(kept) == 0 || got["tool_calls_omitted"] != 20000-len(kept) {
		t.Fatalf("text %q, kept %d, omitted %v", got["text"], len(kept), got["tool_calls_omitted"])
	}
	if first := kept[0].(map[string]string); first["input"] != strings.Repeat("c", 70)+"0" {
		t.Fatalf("calls must keep their order, first = %v", first)
	}
}

func TestBoundChatPostSharesRoomWhenBothAreLong(t *testing.T) {
	post := map[string]any{"peer": "a", "role": "assistant", "text": strings.Repeat("a", 2<<20), "tool_calls": calls(20000)}
	got := BoundChatPost(post, ChatPostLimit)
	if size := postSize(t, got); size > ChatPostLimit {
		t.Fatalf("%d bytes", size)
	}
	if got["text_truncated"] != true || got["tool_calls_omitted"] == nil || len(got["text"].(string)) < ChatPostLimit/3 || len(got["tool_calls"].([]any)) == 0 {
		t.Fatalf("text %d, calls %d, omitted %v", len(got["text"].(string)), len(got["tool_calls"].([]any)), got["tool_calls_omitted"])
	}
}

func TestHeadWithinCutsOnRuneBoundaries(t *testing.T) {
	text := "aé€😀<b"
	for size := 0; size <= 40; size++ {
		head := headWithin(text, size)
		if !utf8.ValidString(head) || !strings.HasPrefix(text, head) {
			t.Fatalf("size %d: %q", size, head)
		}
		raw, _ := json.Marshal(head)
		if len(raw) > size && head != "" {
			t.Fatalf("size %d: %q encodes to %d", size, head, len(raw))
		}
		if next := headWithin(text, size+1); len(next) < len(head) {
			t.Fatalf("size %d: longer room kept less", size)
		}
	}
	if headWithin(text, 100) != text {
		t.Fatal("a text that fits is kept whole")
	}
}

// TestBoundChatPostBoundsTheWholePost: a delta's single tool_call and the
// envelope fields count too, so no post shape escapes the limit.
func TestBoundChatPostBoundsTheWholePost(t *testing.T) {
	huge := strings.Repeat("x", 1<<20)
	delta := map[string]any{"peer": "a", "role": "assistant", "turn_id": "t1", "kind": "tool_use", "text": huge, "tool_call": map[string]string{"name": huge, "input": "y"}}
	got := BoundChatPost(delta, ChatPostLimit)
	if size := postSize(t, got); size > ChatPostLimit {
		t.Fatalf("delta: %d bytes", size)
	}
	if got["tool_call"] != nil || got["tool_calls_omitted"] != 1 || got["tool_calls"] != nil {
		t.Fatalf("delta tool_call %v omitted %v", got["tool_call"] != nil, got["tool_calls_omitted"])
	}
	small := map[string]any{"peer": "a", "role": "assistant", "text": huge, "tool_call": map[string]string{"name": "Bash", "input": "ls"}}
	if got := BoundChatPost(small, ChatPostLimit); got["tool_call"] == nil || got["tool_calls_omitted"] != nil {
		t.Fatalf("a short tool_call must stay: %v", got["tool_call"])
	}
	envelope := map[string]any{"peer": huge, "role": "assistant", "session_id": huge, "text": "hi"}
	got = BoundChatPost(envelope, ChatPostLimit)
	if size := postSize(t, got); size > ChatPostLimit || len(got["peer"].(string)) > chatPostFieldLimit || got["text"] != "hi" {
		t.Fatalf("envelope: %d bytes, peer %d", size, len(got["peer"].(string)))
	}
}
