// fakeapp is a minimal Codex App Server for smoke tests: one loaded thread,
// answers the methods the codex bridge calls, and logs every request.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func main() {
	sock, threadID, cwd := os.Args[1], os.Args[2], os.Args[3]
	_ = os.MkdirAll(filepath.Dir(sock), 0o700)
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		log.Fatal(err)
	}
	thread := map[string]any{"id": threadID, "cwd": cwd, "status": map[string]any{"type": "idle"}, "turns": []any{}}
	log.Printf("fakeapp listening on %s, thread %s", sock, threadID)
	log.Fatal(http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(1 << 24)
		ctx := context.Background()
		var mu sync.Mutex
		for {
			var req map[string]any
			if err := wsjson.Read(ctx, conn, &req); err != nil {
				return
			}
			raw, _ := json.Marshal(req["params"])
			log.Printf("CALL %v %s", req["method"], raw)
			if req["id"] == nil {
				continue // client notification
			}
			result := map[string]any{}
			switch req["method"] {
			case "thread/loaded/list":
				result["data"] = []string{threadID}
			case "thread/read":
				result["thread"] = thread
			case "initialize":
				result["userAgent"] = "fakeapp"
			}
			mu.Lock()
			_ = wsjson.Write(ctx, conn, map[string]any{"id": req["id"], "result": result})
			mu.Unlock()
			fmt.Print("")
		}
	})))
}
