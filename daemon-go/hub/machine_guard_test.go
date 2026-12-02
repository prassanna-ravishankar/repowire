package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A daemon reached directly never acts for another machine.
func TestMachineGuard(t *testing.T) {
	ran := 0
	h := MachineGuard("laptop", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran++ }))
	for _, tc := range []struct {
		name, url, header string
		want              int
	}{
		{"no machine named", "/spawn", "", 200},
		{"this machine by header", "/spawn", "laptop", 200},
		{"this machine by parameter", "/spawn?machine=laptop", "", 200},
		{"another machine by header", "/spawn", "desk", http.StatusMisdirectedRequest},
		{"another machine by parameter", "/events/stream?machine=desk", "", http.StatusMisdirectedRequest},
	} {
		before := ran
		req := httptest.NewRequest(http.MethodPost, tc.url, nil)
		if tc.header != "" {
			req.Header.Set("X-Repowire-Machine", tc.header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		acted := ran > before
		if w.Code != tc.want || acted != (tc.want == 200) {
			t.Fatalf("%s: %d (acted %v), want %d", tc.name, w.Code, acted, tc.want)
		}
		if tc.want != 200 {
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["error"] != "machine_mismatch" || out["self"] != "laptop" {
				t.Fatalf("%s: body %+v", tc.name, out)
			}
		}
	}
}
