package hub

import (
	"net/http"

	"github.com/repowire/repowire/daemon-go/config"
)

// WithRelayKeySwap gives the hub what moves the relay connection to a new
// key (relay.Client.SetKey), for reloadRelayKey.
func (h *Hub) WithRelayKeySwap(swap func(key string)) *Hub {
	h.relayKeySwap = swap
	return h
}

// reloadRelayKey is POST /relay/reload-key: the daemon takes relay.api_key
// from the config again, after `repowire relay rotate-key` saved a new one,
// and reconnects with it without a restart. The key never crosses this
// route: the daemon reads it from the config itself.
func (h *Hub) reloadRelayKey(w http.ResponseWriter, _ *http.Request) {
	cfg, err := config.Load()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "config: "+err.Error())
		return
	}
	key := cfg.Relay.APIKey
	h.relayMu.Lock()
	enabled := h.relay != nil && h.relay.Enabled
	changed := enabled && key != "" && key != h.relay.APIKey
	if changed {
		h.relay.APIKey = key
	}
	h.relayMu.Unlock()
	switch {
	case !enabled:
		writeError(w, http.StatusConflict, "the relay is not enabled on this daemon")
		return
	case key == "":
		writeError(w, http.StatusConflict, "relay.api_key is empty")
		return
	}
	if changed && h.relayKeySwap != nil {
		h.relayKeySwap(key)
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": changed})
}
