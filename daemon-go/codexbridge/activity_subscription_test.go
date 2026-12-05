package codexbridge

import (
	"sync"
	"testing"
)

// Source-derived fake of rust-v0.174.0 subscription boundaries, not an
// execution of upstream Rust or evidence that resume is observer-only.
// One instance represents one initialized connection. Loaded threads survive
// reconnect; subscriptions do not. IDs are exact, never names or paths.
type activitySubscriptions struct {
	mu                 sync.Mutex
	loaded             map[string]bool
	subscribed         map[string]bool
	attributionChanges int
	coldLoads          int
}

func newActivitySubscriptions(ids ...string) *activitySubscriptions {
	s := &activitySubscriptions{loaded: map[string]bool{}, subscribed: map[string]bool{}}
	for _, id := range ids {
		s.loaded[id] = true
	}
	return s
}
func (s *activitySubscriptions) delivers(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.subscribed[id]
}
func (s *activitySubscriptions) resume(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded[id] {
		s.coldLoads++
		s.loaded[id] = true
	}
	s.attributionChanges++
	s.subscribed[id] = true
}
func (s *activitySubscriptions) created(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded[id] = true
	s.subscribed[id] = true
}
func (s *activitySubscriptions) reconnect() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subscribed = map[string]bool{}
}
func TestActivitySubscriptionSourceBoundaries(t *testing.T) {
	s := newActivitySubscriptions("existing")
	if s.delivers("existing") {
		t.Fatal("initialization attached existing thread")
	}
	s.created("new") // normal initialized non-message-board client autoattaches.
	if !s.delivers("new") || s.delivers("existing") || s.delivers("other") {
		t.Fatal("new-thread identity boundary")
	}
	s.resume("existing")
	if !s.delivers("existing") || s.attributionChanges != 1 || s.coldLoads != 0 {
		t.Fatal("running resume effects")
	}
	s.reconnect()
	if s.delivers("existing") || s.delivers("new") {
		t.Fatal("subscription survived reconnect")
	}
	s.resume("existing")
	if !s.delivers("existing") || s.delivers("new") {
		t.Fatal("reconnect requires exact resubscription")
	}
	// A previously loaded/listed thread can disappear before public resume.
	delete(s.loaded, "new")
	s.resume("new")
	if s.coldLoads != 1 {
		t.Fatal("loaded-to-gone race must model cold load")
	}
}
