package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type questionEvents struct {
	mu    sync.Mutex
	types []string
}

func (l *questionEvents) AddEvent(_ context.Context, typ string, _ map[string]any) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.types = append(l.types, typ)
	return ""
}

func (l *questionEvents) seen() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.types, ",")
}

func permission(cid string, grant *GrantKey) BlockingQuestion {
	return BlockingQuestion{
		Prompt: "Run Bash?", Scope: "tool_permission", Wait: 2 * time.Second, CorrelationID: cid, From: "alpha",
		Options: []BlockingOption{{ID: AllowOption, Title: "Allow"}, {ID: AllowSessionOption, Title: "Allow for this session"}},
		Grant:   grant,
	}
}

// answerWhenOpen answers cid as soon as it is registered.
func answerWhenOpen(t *testing.T, asks *AskTracker, cid, option string) {
	t.Helper()
	go func() {
		for i := 0; i < 200; i++ {
			if _, err := asks.Answer(context.Background(), cid, Answer{Outcome: "answered", OptionID: &option}); err == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Errorf("%s never opened", cid)
	}()
}

func TestABlockingQuestionNeedsAPromptAndAnAllowOption(t *testing.T) {
	q := NewBlockingQuestions(NewAskTracker(0), &questionEvents{}, &ApprovalGrants{})
	if _, err := q.Ask(context.Background(), BlockingQuestion{}); !errors.Is(err, ErrPromptRequired) {
		t.Fatalf("no prompt: %v", err)
	}
	if _, err := q.Ask(context.Background(), BlockingQuestion{Prompt: "x", Scope: "tool_permission"}); !errors.Is(err, ErrNoAllowOption) {
		t.Fatalf("no options: %v", err)
	}
	var tooLong *TextTooLongError
	if _, err := q.Ask(context.Background(), BlockingQuestion{Prompt: strings.Repeat("x", MessageTextLimit+1)}); !errors.As(err, &tooLong) {
		t.Fatalf("too long: %v", err)
	}
}

// An unanswered permission times out, recorded as what happened (#1278): its
// caller refuses anything but allow, so it still fails closed, and nothing
// says a person denied it.
func TestAnUnansweredPermissionAndAnUnansweredQuestionTimeOut(t *testing.T) {
	q := NewBlockingQuestions(NewAskTracker(0), &questionEvents{}, &ApprovalGrants{})
	got, err := q.Ask(context.Background(), BlockingQuestion{Prompt: "Run Bash?", Scope: "tool_permission", Wait: 50 * time.Millisecond, Options: []BlockingOption{{ID: AllowOption, Title: "Allow"}}})
	if err != nil || got.Outcome != "timed_out" || got.OptionID != nil {
		t.Fatalf("permission: %+v %v", got, err)
	}
	got, err = q.Ask(context.Background(), BlockingQuestion{Prompt: "Ship it?", Wait: 50 * time.Millisecond})
	if err != nil || got.Outcome != "timed_out" || got.Message == nil || *got.Message != "blocking question timed out" {
		t.Fatalf("question: %+v %v", got, err)
	}
}

func TestTheHumansAllowForThisSessionGrantsTheNextQuestionAtOnce(t *testing.T) {
	asks, events, grants := NewAskTracker(0), &questionEvents{}, &ApprovalGrants{}
	q := NewBlockingQuestions(asks, events, grants)
	key := GrantKey{Peer: "p-1", Session: "s-1", Tool: "Bash"}

	grants.Intend("cid-1", "dashboard")
	answerWhenOpen(t, asks, "cid-1", AllowSessionOption)
	got, err := q.Ask(context.Background(), permission("cid-1", &key))
	if err != nil || got.Outcome != "answered" || *got.OptionID != AllowOption || got.Grant != "session" {
		t.Fatalf("first: %+v %v", got, err)
	}
	if list := grants.List("p-1"); len(list) != 1 || list[0].GrantedVia != "dashboard" {
		t.Fatalf("grants: %+v", list)
	}

	got, err = q.Ask(context.Background(), permission("cid-2", &key))
	if err != nil || got.Outcome != "answered" || *got.OptionID != AllowOption || got.Grant != "session" || got.CorrelationID != "cid-2" {
		t.Fatalf("second: %+v %v", got, err)
	}
	if want := "ask,approval_grant_created,approval_granted"; events.seen() != want {
		t.Fatalf("events %q, want %q", events.seen(), want)
	}
}

func TestAllowForThisSessionWithoutTheHumanOrAProvenAskerAllowsOnce(t *testing.T) {
	asks, grants := NewAskTracker(0), &ApprovalGrants{}
	q := NewBlockingQuestions(asks, &questionEvents{}, grants)
	key := GrantKey{Peer: "p-1", Session: "s-1", Tool: "Bash"}

	// No intent: the answer did not come from the human.
	answerWhenOpen(t, asks, "cid-1", AllowSessionOption)
	got, err := q.Ask(context.Background(), permission("cid-1", &key))
	if err != nil || *got.OptionID != AllowOption || got.Grant != "" {
		t.Fatalf("no intent: %+v %v", got, err)
	}
	// The human's intent, but no proven asker to file it under.
	grants.Intend("cid-2", "app")
	answerWhenOpen(t, asks, "cid-2", AllowSessionOption)
	got, err = q.Ask(context.Background(), permission("cid-2", nil))
	if err != nil || *got.OptionID != AllowOption || got.Grant != "" {
		t.Fatalf("no asker: %+v %v", got, err)
	}
	if list := grants.List("p-1"); len(list) != 0 {
		t.Fatalf("grants: %+v", list)
	}
}

func TestABlockingQuestionWaitsAtMost55Seconds(t *testing.T) {
	asks := NewAskTracker(0)
	q := NewBlockingQuestions(asks, &questionEvents{}, &ApprovalGrants{})
	answerWhenOpen(t, asks, "cid-long", AllowOption)
	if _, err := q.Ask(context.Background(), BlockingQuestion{Prompt: "Ship it?", Wait: time.Hour, CorrelationID: "cid-long", Options: []BlockingOption{{ID: AllowOption, Title: "Yes"}}}); err != nil {
		t.Fatal(err)
	}
	ask, ok := asks.Get("cid-long")
	if !ok || ask.Question["timeout_seconds"] != 55.0 {
		t.Fatalf("timeout_seconds %v, want 55", ask.Question["timeout_seconds"])
	}
}
