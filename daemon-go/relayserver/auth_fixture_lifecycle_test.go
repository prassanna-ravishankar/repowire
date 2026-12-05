package relayserver

import (
	"testing"
	"time"
)

func TestAuthFixtureHomeAnnouncementHasLiveConnection(t *testing.T) {
	f := newAuthFixture(t)
	owner, _ := f.s.tokens.validate(f.key)
	laptop := f.s.daemon(owner.UserID, "laptop")
	if laptop == nil {
		t.Fatal("fixture laptop missing")
	}
	if laptop.ws == nil {
		t.Error("online fixture laptop has no writable socket")
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("actual home announcement panicked on fixture connection: %T", r)
		}
	}()
	f.s.announceHome(owner.UserID, "laptop")
	select {
	case <-f.laptopRead:
	case <-time.After(5 * time.Second):
		t.Error("fixture laptop did not read home announcement")
	}
}
