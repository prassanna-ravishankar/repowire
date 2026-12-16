package service

import (
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A place's circle comes from its evidence alone, whichever plug answered:
// the session under the session boundary (the default), the stable window id
// under the window boundary, and the label's session when the plug gave none.
func TestPlaceEvidenceCircle(t *testing.T) {
	ev := &PlaceEvidence{Kind: "tmux", SessionName: "mesh", WindowID: "@7", Label: "mesh:work"}
	for boundary, want := range map[proto.CircleBoundary]string{"": "mesh", proto.CircleBoundarySession: "mesh", proto.CircleBoundaryWindow: "window-7"} {
		if got := ev.Circle(boundary); got != want {
			t.Errorf("Circle(%q) = %q, want %q", boundary, got, want)
		}
	}
	if got := (&PlaceEvidence{Label: "mesh:work"}).Circle(proto.CircleBoundarySession); got != "mesh" {
		t.Errorf("label fallback = %q, want mesh", got)
	}
	if got := (&PlaceEvidence{SessionName: "mesh"}).Circle(proto.CircleBoundaryWindow); got != "" {
		t.Errorf("a plug without windows resolved a window circle: %q", got)
	}
	if got := (*PlaceEvidence)(nil).Circle(proto.CircleBoundarySession); got != "" {
		t.Errorf("no evidence resolved a circle: %q", got)
	}
}
