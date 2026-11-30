package service

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckMessageCountsEveryPartInBytes(t *testing.T) {
	if err := CheckMessage(strings.Repeat("a", MessageTextLimit)); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	var tooLong *TextTooLongError
	if err := CheckMessage(strings.Repeat("a", MessageTextLimit+1)); !errors.As(err, &tooLong) || tooLong.Size != MessageTextLimit+1 {
		t.Fatalf("one byte over: %v", err)
	}
	// A multi-byte character at the boundary counts in full.
	if err := CheckMessage(strings.Repeat("a", MessageTextLimit-2) + "é"); err != nil {
		t.Fatalf("2-byte char ending at the limit: %v", err)
	}
	if err := CheckMessage(strings.Repeat("a", MessageTextLimit-1) + "é"); err == nil {
		t.Fatal("2-byte char crossing the limit must be refused")
	}
	// Parts add up: text, a *string, and every string in a question.
	half := strings.Repeat("a", MessageTextLimit/2)
	msg := half
	if err := CheckMessage(half, &msg); err != nil {
		t.Fatalf("two halves: %v", err)
	}
	options := make([]any, 0, 300)
	for i := 0; i < 300; i++ {
		options = append(options, map[string]any{"id": "o", "title": strings.Repeat("t", 250)})
	}
	if err := CheckMessage("pick one", map[string]any{"kind": "choice", "options": options}); err == nil {
		t.Fatal("many small option titles that together exceed the limit must be refused")
	}
	var nilText *string
	if err := CheckMessage(nilText, nil, 42); err != nil {
		t.Fatalf("absent parts count as nothing: %v", err)
	}
}
