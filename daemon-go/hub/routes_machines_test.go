package hub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeMachinesRelay struct {
	rows []map[string]any
	home string
	err  error
}

func (f fakeMachinesRelay) MachineDescriptors(context.Context) ([]map[string]any, string, error) {
	return f.rows, f.home, f.err
}

// GET /machines is this machine plus the relay's registry, its own row
// marked self; with the relay off this machine is alone and home.
func TestMachinesRoute(t *testing.T) {
	self := func() map[string]any {
		return map[string]any{"id": "laptop", "kind": "daemon", "capabilities": map[string]bool{"inbox": true}}
	}
	get := func(relay machinesRelay) map[string]any {
		t.Helper()
		h := newTestHub(t)
		if relay == nil {
			h.WithMachines(self, nil)
		} else {
			h.WithMachines(self, relay)
		}
		mux := http.NewServeMux()
		h.registerMachineRoutes(mux)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		resp, err := http.Get(srv.URL + "/machines")
		if err != nil {
			t.Fatal(err)
		}
		return decodeBody(t, resp)
	}
	alone := get(nil)
	rows := anyList(alone["machines"])
	if row, _ := rows[0].(map[string]any); len(rows) != 1 || alone["home_id"] != "laptop" || row["self"] != true || row["home"] != true {
		t.Fatalf("relay off = %+v", alone)
	}
	both := get(fakeMachinesRelay{home: "vm", rows: []map[string]any{{"id": "laptop", "home": false}, {"id": "vm", "home": true}}})
	rows = anyList(both["machines"])
	first, _ := rows[0].(map[string]any)
	second, _ := rows[1].(map[string]any)
	if len(rows) != 2 || both["home_id"] != "vm" || both["self"] != "laptop" || first["self"] != true || second["self"] != nil {
		t.Fatalf("with the relay = %+v", both)
	}
	down := get(fakeMachinesRelay{err: errors.New("relay down")})
	if row, _ := anyList(down["machines"])[0].(map[string]any); down["home_id"] != "" || down["relay_error"] == nil || row["home"] != nil {
		t.Fatalf("relay not answering = %+v (claims nothing about home)", down)
	}
}
