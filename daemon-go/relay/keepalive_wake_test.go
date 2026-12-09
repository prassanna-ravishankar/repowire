package relay

import (
	"context"
	"errors"
	"testing"
	"time"
)

var testPace = keepalivePace{interval: 20 * time.Second, check: 2 * time.Second, early: 3 * time.Second, quick: 5 * time.Second, slept: 3 * time.Second}

// fakeTime is the two clocks the keepalive reads; a sleep moves the wall
// clock alone, as it does on macOS and Linux.
type fakeTime struct {
	wall time.Time
	mono time.Duration
}

func (f *fakeTime) pass(d time.Duration)  { f.wall, f.mono = f.wall.Add(d), f.mono+d }
func (f *fakeTime) sleep(d time.Duration) { f.wall = f.wall.Add(d) }

// The first ping goes out soon after connecting, with a short pong wait;
// then one every interval, each waiting the interval.
func TestPingClockPingsEarlyThenEveryInterval(t *testing.T) {
	f := &fakeTime{wall: time.Unix(1_800_000_000, 0)}
	c := newPingClock(testPace, f.wall, f.mono)
	f.pass(2 * time.Second)
	if due, _, _ := c.look(f.wall, f.mono); due {
		t.Fatal("a ping 2s after connecting, want the first at 3s")
	}
	f.pass(2 * time.Second)
	if due, wait, _ := c.look(f.wall, f.mono); !due || wait != testPace.quick {
		t.Fatalf("at 4s: due %v, wait %s; want the early ping with the quick wait", due, wait)
	}
	c.answered(f.mono)
	f.pass(18 * time.Second)
	if due, _, _ := c.look(f.wall, f.mono); due {
		t.Fatal("a ping 18s after the last, want one every 20s")
	}
	f.pass(2 * time.Second)
	if due, wait, _ := c.look(f.wall, f.mono); !due || wait != testPace.interval {
		t.Fatalf("20s after the last: due %v, wait %s; want a regular ping", due, wait)
	}
}

// A sleep (wall time running ahead of monotonic time) makes a ping due at
// the first look after the wake, with the quick wait. Clock skew under the
// threshold does not.
func TestPingClockPingsAtOnceAfterASleep(t *testing.T) {
	f := &fakeTime{wall: time.Unix(1_800_000_000, 0)}
	c := newPingClock(testPace, f.wall, f.mono)
	f.pass(4 * time.Second)
	c.look(f.wall, f.mono)
	c.answered(f.mono)

	f.pass(2 * time.Second)
	f.sleep(2 * time.Second) // an NTP step, not a sleep
	if due, _, woke := c.look(f.wall, f.mono); due || woke {
		t.Fatalf("2s of skew: due %v, woke %v; want neither", due, woke)
	}
	f.sleep(10 * time.Minute)
	f.pass(2 * time.Second)
	if due, wait, woke := c.look(f.wall, f.mono); !due || !woke || wait != testPace.quick {
		t.Fatalf("after a sleep: due %v, woke %v, wait %s; want a quick ping now", due, woke, wait)
	}
}

// One look at a time: after a sleep, a link that no longer answers is
// closed at the first look and one quick wait, not a ping interval and a
// full wait later.
func TestKeepaliveClosesALinkDeadAfterASleepAtOnce(t *testing.T) {
	session, _ := keepalivePeer(t, 0)
	f := &fakeTime{wall: time.Unix(1_800_000_000, 0)}
	clock := newPingClock(testPace, f.wall, f.mono)
	var waits []time.Duration
	dead := false
	ping := func(ctx context.Context) error {
		deadline, _ := ctx.Deadline()
		waits = append(waits, time.Until(deadline).Round(time.Second))
		if dead {
			return errors.New("no pong")
		}
		return nil
	}
	look := func() bool { return keepaliveLook(context.Background(), session, clock, f.wall, f.mono, ping) }

	f.pass(4 * time.Second)
	if look() || len(waits) != 1 || waits[0] != testPace.quick {
		t.Fatalf("early look: pings %v, want one with the quick wait", waits)
	}
	f.pass(2 * time.Second)
	if look() || len(waits) != 1 {
		t.Fatalf("pings %v 2s after the early one, want none", waits)
	}
	dead = true
	f.sleep(30 * time.Minute)
	f.pass(2 * time.Second)
	if closed := look(); !closed || len(waits) != 2 || waits[1] != testPace.quick {
		t.Fatalf("first look after the wake: closed %v, pings %v; want a quick ping that closes the link", closed, waits)
	}
}
