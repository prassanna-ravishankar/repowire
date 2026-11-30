package hub

// routes_paging.go holds the paging convention every list route shares
// (rfcs/bounded-lists.md): opt-in pages, a clamped limit, an opaque keyset
// cursor, newest first, and next_cursor in every paged response.

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/repowire/repowire/daemon-go/state"
)

// pageMax is the largest page any list route serves.
const pageMax = 500

// encodeCursor is the opaque form of a keyset position.
func encodeCursor(c state.PageCursor) string {
	raw, _ := json.Marshal([]string{c.At, c.ID})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeCursor reads a cursor from encodeCursor; anything else is a 400.
func decodeCursor(s string) (state.PageCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	var parts []string
	if err == nil {
		err = json.Unmarshal(raw, &parts)
	}
	if err != nil || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return state.PageCursor{}, routeErr(http.StatusBadRequest, "malformed cursor")
	}
	return state.PageCursor{At: parts[0], ID: parts[1]}, nil
}

// pageLimit is limit clamped to [1, most]; nil gives def.
func pageLimit(limit *int, def, most int) int {
	if limit == nil {
		return def
	}
	return min(max(*limit, 1), most)
}

// queryLimit reads an optional limit: nil when absent, def when not a number.
func queryLimit(q url.Values, def int) *int {
	if !q.Has("limit") {
		return nil
	}
	v, err := strconv.Atoi(q.Get("limit"))
	if err != nil {
		v = def
	}
	return &v
}

// nextPage trims rows read with limit+1 to limit and returns the cursor for
// the page after them, nil on the last page.
func nextPage[T any](rows []T, limit int, key func(T) state.PageCursor) ([]T, *string) {
	if len(rows) <= limit {
		return rows, nil
	}
	rows = rows[:limit]
	next := encodeCursor(key(rows[limit-1]))
	return rows, &next
}
