package hub

import (
	"net/http"
	"strings"
)

// MachineGuard refuses a request aimed at another machine (rfcs/machines.md).
// The relay routes by X-Repowire-Machine or ?machine= and removes both before
// a request reaches the daemon it chose, so a daemon that still sees one
// naming another machine was reached directly (the local dashboard, the app
// on the LAN) and must not act for that machine: a spawn aimed at desk would
// run here. It answers 421 machine_mismatch with its own id instead. A
// request naming this machine, or none, passes.
func MachineGuard(self string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		named := strings.TrimSpace(r.Header.Get("X-Repowire-Machine"))
		if named == "" {
			named = strings.TrimSpace(r.URL.Query().Get("machine"))
		}
		if named != "" && self != "" && named != self {
			writeJSON(w, http.StatusMisdirectedRequest, map[string]any{"error": "machine_mismatch", "self": self, "machine": named,
				"detail": "this is " + self + ", not " + named + "; reach " + named + " through the relay"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
