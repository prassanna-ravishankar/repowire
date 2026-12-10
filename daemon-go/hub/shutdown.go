package hub

import (
	"context"
	"log"
	"time"
)

// ShutdownParts are the components the hub's shutdown stops after its own
// background work. A nil part is skipped: the test stack runs without an ACP
// plug, an exit watch or ask persistence.
type ShutdownParts struct {
	ACP       interface{ Close(context.Context) }
	Inbox     interface{ Close() }
	Delivery  interface{ Close() }
	ExitWatch interface{ Close() }
	Registry  interface{ Close() }
	Asks      interface{ Flush(context.Context) error }
	Store     interface{ Close() error }
}

// Shutdown stops the hub's background work and p in the one order the daemon
// and the hub's test stack share (#1192), the store last.
//
// delivery.Close() before reg.Close() is load-bearing: closing PeerDelivery's
// closeCh unblocks any deferBroadcastUntilSeedSettled goroutine parked in the
// (up to 25s) seed-gate poll, so the registry's Close (which joins
// LazyRepairAsync goroutines, which can call back into delivery) doesn't
// itself wait out that poll. Both must finish before
// store.Close() — either can still touch the DB.
//
// Known limitation (tracked as repowire-fk4): per-connection WS handler
// goroutines spawned by HandleWS are NOT drained here — srv.Shutdown stops
// accepting new connections but does not close already-hijacked sockets. A
// live WS read loop can still be running when store.Close() returns; closing
// it requires a hub-level socket sweep, which is out of scope for this fix.
// The hub's replay workers and receipt waits write to the store and can
// mark the human's mail read through the inbox: joined first (#1099).
// ACP agents are daemon children: stop them while the registry and the
// store can still record them offline.
func (h *Hub) Shutdown(p ShutdownParts) {
	if p.ACP != nil {
		p.ACP.Close(context.Background())
	}
	h.CloseBackground()
	if p.Inbox != nil {
		p.Inbox.Close() // joins in-flight surface pushes before the store closes
	}
	if p.Delivery != nil {
		p.Delivery.Close()
	}
	if p.ExitWatch != nil {
		p.ExitWatch.Close()
	}
	if p.Registry != nil {
		p.Registry.Close()
	}
	// Last before the store closes: the open asks as they stand once every
	// component that can still change them has stopped (#718). Write-through
	// already holds them; this stops it and covers any change it missed.
	if p.Asks != nil {
		flushCtx, flushDone := context.WithTimeout(context.Background(), 5*time.Second)
		if err := p.Asks.Flush(flushCtx); err != nil {
			log.Printf("asks: shutdown flush failed, the next start restores the last written state: %v", err)
		}
		flushDone()
	}
	if p.Store != nil {
		if err := p.Store.Close(); err != nil {
			log.Printf("close state db: %v", err)
		}
	}
}
