package proto

import (
	"encoding/json"
	"fmt"
)

// FrameTooLargeError is a frame no client could read: over FrameReadLimit
// once encoded (rfcs/text-limits.md rule 3). It is not a transport failure,
// so a sender must not queue it for a retry that can never succeed.
type FrameTooLargeError struct{ Size int }

func (e *FrameTooLargeError) Error() string {
	return fmt.Sprintf("frame is %d bytes once encoded; a peer reads at most %d", e.Size, FrameReadLimit)
}

// EncodeFrame encodes a frame for the wire, or returns a *FrameTooLargeError
// when no client could read it.
func EncodeFrame(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(raw) > FrameReadLimit {
		return nil, &FrameTooLargeError{Size: len(raw)}
	}
	return raw, nil
}
