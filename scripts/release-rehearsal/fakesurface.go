// fakesurface connects to a daemon as the Telegram inbox surface, logs every
// inbox_item it is pushed, receipts each as pushed, and exits after a timeout.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func main() {
	url, wait := os.Args[1], os.Args[2]
	d, _ := time.ParseDuration(wait)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.CloseNow()
	connect := map[string]any{"type": "connect", "display_name": "telegram", "circle": "default",
		"backend": "claude-code", "role": "service", "path": "/telegram", "capabilities": []string{"inbox_surface"}}
	if tok := os.Getenv("RW_TOKEN"); tok != "" {
		connect["auth_token"] = tok // the sandbox daemon has a token
	}
	_ = wsjson.Write(ctx, conn, connect)
	n := 0
	for {
		var frame map[string]any
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			return
		}
		switch frame["type"] {
		case "connected":
			fmt.Println("CONNECTED", frame["session_id"])
		case "inbox_item":
			n++
			item, _ := frame["item"].(map[string]any)
			fmt.Printf("INBOX_ITEM %v %q\n", item["kind"], item["text"])
			_ = wsjson.Write(ctx, conn, map[string]any{"type": "delivery_ack", "delivery_id": frame["delivery_id"],
				"status": "pushed", "surface_ref": fmt.Sprint(1000 + n)})
		}
	}
}
