package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A structured error is flat (#871): its fields at the top, and detail the
// sentence a person reads (its own, else its hint, message or error code).
func TestStructuredErrorsAreFlat(t *testing.T) {
	for _, c := range []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"error": "home_offline", "detail": "Home machine alpha is offline."}, "Home machine alpha is offline."},
		{map[string]any{"error": "ask_moved", "hint": "beta holds it now.", "holder": "beta"}, "beta holds it now."},
		{map[string]any{"error": "peer_switching", "message": "Mid-switch."}, "Mid-switch."},
		{map[string]any{"error": "expired"}, "expired"},
	} {
		rec := httptest.NewRecorder()
		writeRouteError(rec, routeErr(http.StatusConflict, c.in))
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["detail"] != c.want || body["error"] != c.in["error"] {
			t.Errorf("%v -> %v", c.in, body)
		}
		for k, v := range c.in {
			if k != "detail" && body[k] != v {
				t.Errorf("%v: field %s = %v, want it at the top", c.in, k, body[k])
			}
		}
	}
}
