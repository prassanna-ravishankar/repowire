package service

import "testing"

// Every close reason the tracker emits maps to how the human's item reads.
func TestCloseResolution(t *testing.T) {
	timedOut := &Ask{Answer: &Answer{Outcome: "timed_out"}}
	answered := &Ask{Answer: &Answer{Outcome: "answered"}}
	msg := "blocking question timed out"
	deniedByDefault := &Ask{Answer: &Answer{Outcome: "denied", Message: &msg},
		Question: map[string]any{"default_answer": map[string]any{"outcome": "denied", "message": msg}}}
	for _, tc := range []struct {
		ask    *Ask
		reason string
		held   bool
		want   string
	}{
		{&Ask{}, "ack", true, ""},
		{&Ask{}, "ack_with_msg", true, ""},
		{&Ask{}, "declined", true, ""},
		{&Ask{}, "cancelled", true, ""},
		{answered, "answered", true, ""},
		{timedOut, "answered", true, ResolutionExpired},
		{&Ask{}, "evicted", true, ResolutionExpired},
		{&Ask{}, "reply_to", true, ResolutionClosed},
		{&Ask{}, "send_failed", true, ResolutionClosed},
		{&Ask{}, "peer_not_addressable", true, ResolutionClosed},
		{deniedByDefault, "answered", true, ResolutionExpired},
		{&Ask{}, "evicted", false, ResolutionExpired},
		{&Ask{}, "ack", false, ResolutionClosed},
		{&Ask{}, "cancelled", false, ""},
	} {
		got, why := closeResolution(tc.ask, tc.reason, tc.held)
		if got != tc.want || (got != "" && why == "") {
			t.Errorf("%s held=%v: %q (%q), want %q", tc.reason, tc.held, got, why, tc.want)
		}
	}
}
