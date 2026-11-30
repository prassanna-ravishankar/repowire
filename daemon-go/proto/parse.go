package proto

import "encoding/json"

// ParseEnvelope decodes only the "type" discriminator from a raw wire frame,
// leaving the concrete payload for a second unmarshal into the matching frame.
func ParseEnvelope(raw []byte) (FrameType, error) {
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", err
	}
	return env.Type, nil
}

// FrameReadLimit is the largest frame a client of the daemon's /ws reads.
// The WebSocket library's default (32 KiB) is smaller than a frame that
// carries one long message, and a frame over a client's limit closes its
// socket instead of being delivered (#673). It matches the relay tunnel's
// frame limit.
const FrameReadLimit = 16 << 20
