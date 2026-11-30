package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/repowire/repowire/daemon-go/service"
)

type routeError struct {
	status int
	detail any
}

// Error renders structured details as JSON so non-HTTP callers (MCP tools)
// see the same fields the HTTP body carries, not Go's map formatting.
func (e *routeError) Error() string {
	switch e.detail.(type) {
	case string:
		return e.detail.(string)
	case map[string]any, []any:
		if raw, err := json.Marshal(e.detail); err == nil {
			return string(raw)
		}
	}
	return fmt.Sprint(e.detail)
}

func routeErr(status int, detail any) error { return &routeError{status: status, detail: detail} }

func writeRouteError(w http.ResponseWriter, err error) {
	if writeTextTooLong(w, err) {
		return
	}
	var re *routeError
	if errors.As(err, &re) {
		writeJSONError(w, re.status, re.detail)
		return
	}
	writeJSONError(w, http.StatusInternalServerError, err.Error())
}

// writeTextTooLong answers a message over the text limit (rfcs/text-limits.md)
// with 413, the limit and the size, so a sender can split it or attach the
// rest. It reports whether err was that refusal.
func writeTextTooLong(w http.ResponseWriter, err error) bool {
	var tooLong *service.TextTooLongError
	if !errors.As(err, &tooLong) {
		return false
	}
	writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"detail": tooLong.Error(), "limit": tooLong.Limit, "size": tooLong.Size})
	return true
}

// maxJSONBody is the largest JSON request body a control route reads. A
// message is at most 64,000 bytes of text, so this leaves room for any
// envelope while bounding memory.
const maxJSONBody = 1 << 20

// readJSONBody decodes a request body of at most maxJSONBody. A larger body is
// a 413, other decode errors a 400; it reports whether dst was filled.
func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body is larger than %d bytes", maxJSONBody))
			return false
		}
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}
