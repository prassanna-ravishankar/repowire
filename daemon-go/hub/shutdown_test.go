package hub

import (
	"context"
	"reflect"
	"testing"
)

// orderLog records which shutdown part closed when.
type orderLog []string

type closer struct {
	log  *orderLog
	name string
}

func (c closer) Close()                      { *c.log = append(*c.log, c.name) }
func (c closer) CloseCtx(context.Context)    { *c.log = append(*c.log, c.name) }
func (c closer) Flush(context.Context) error { *c.log = append(*c.log, c.name); return nil }

type ctxCloser struct{ closer }

func (c ctxCloser) Close(ctx context.Context) { c.CloseCtx(ctx) }

type errCloser struct{ closer }

func (c errCloser) Close() error { c.closer.Close(); return nil }

// TestShutdownOrder pins the daemon's shutdown order (#1192): the ACP plug,
// the hub's background work, the inbox, delivery, the exit watch, the
// registry, the asks' flush, and the store last.
func TestShutdownOrder(t *testing.T) {
	var got orderLog
	h := newTestHub(t)
	h.Shutdown(ShutdownParts{
		ACP:       ctxCloser{closer{&got, "acp"}},
		Inbox:     closer{&got, "inbox"},
		Delivery:  closer{&got, "delivery"},
		ExitWatch: closer{&got, "exit_watch"},
		Registry:  closer{&got, "registry"},
		Asks:      closer{&got, "asks"},
		Store:     errCloser{closer{&got, "store"}},
	})
	want := orderLog{"acp", "inbox", "delivery", "exit_watch", "registry", "asks", "store"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shutdown order = %v, want %v", got, want)
	}
}

// TestShutdownSkipsMissingParts: the test stack passes only what it has.
func TestShutdownSkipsMissingParts(t *testing.T) {
	var got orderLog
	h := newTestHub(t)
	h.Shutdown(ShutdownParts{Delivery: closer{&got, "delivery"}, Store: errCloser{closer{&got, "store"}}})
	if want := (orderLog{"delivery", "store"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("shutdown = %v, want %v", got, want)
	}
}
