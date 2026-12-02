package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/repowire/repowire/daemon-go/service"
)

type routeError struct {
	status int
	detail any
	// code, when set, is a machine-readable reason written beside a string
	// detail: {"detail": ..., "code": ...}.
	code string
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

// routeErrCode is routeErr with a machine-readable code beside the detail.
func routeErrCode(status int, code, detail string) error {
	return &routeError{status: status, detail: detail, code: code}
}

func writeRouteError(w http.ResponseWriter, err error) {
	if writeTextTooLong(w, err) {
		return
	}
	var re *routeError
	if errors.As(err, &re) {
		if re.code != "" {
			writeJSON(w, re.status, map[string]any{"detail": re.detail, "code": re.code})
			return
		}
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

// decodeWholeBody decodes a body that must be exactly one JSON value of at
// most limit bytes. Anything after the value, even a long run of whitespace,
// is read too, so the limit covers the whole body; a larger body fails with
// an *http.MaxBytesError.
func decodeWholeBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if next := dec.Decode(&extra); next != io.EOF {
		if next == nil {
			return errors.New("unexpected data after the JSON value")
		}
		return next
	}
	return nil
}

// readJSONBody decodes a request body of at most maxJSONBody. A larger body is
// a 413, other decode errors a 400; it reports whether dst was filled.
func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := decodeWholeBody(w, r, dst, maxJSONBody); err != nil {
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
