package mobile

import (
	"context"
	"log"
)

// warnOnce posts a reply's delivery warning (#1435) under it, once. A repeat
// of the reply (a redelivered update, a restart) gets the daemon's first
// outcome back, warning included (#1445), so the posted warning is recorded
// as a rendering of the reply's own item on this surface: an item already
// rendered here has had its warning shown. That record is the daemon's, so
// it outlives a restart, and a reply to the warning continues the thread.
// A failed post is logged, never a failed reply. post returns the warning's
// message ref.
func warnOnce(ctx context.Context, d *DaemonPeer, surface string, result map[string]any, post func(string) (string, error)) {
	warning, item := textField(result, "warning"), textField(result, "sent_item")
	if warning == "" || item != "" && d.RenderedRef(ctx, item, surface) != "" {
		return
	}
	ref, err := post(warning)
	if err != nil {
		log.Printf("%s: post a reply's warning: %v", surface, err)
		return
	}
	if ref != "" && item != "" {
		if err := d.RecordRendered(ctx, item, surface, ref); err != nil {
			log.Printf("%s: record a reply's warning: %v", surface, err)
		}
	}
}
