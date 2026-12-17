package service

import (
	"testing"
	"time"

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

// fakePlug records which plug a call reached.
type fakePlug struct {
	kind  string
	calls *[]string
}

func (f fakePlug) Kind() string { return f.kind }
func (f fakePlug) Reserve(SpawnConfig) (PanePlacement, error) {
	*f.calls = append(*f.calls, f.kind+".reserve")
	return PanePlacement{}, nil
}
func (f fakePlug) Launch(SpawnConfig) (SpawnResult, error) {
	*f.calls = append(*f.calls, f.kind+".launch")
	return SpawnResult{}, nil
}
func (f fakePlug) Stop(string) bool {
	*f.calls = append(*f.calls, f.kind+".stop")
	return true
}
func (f fakePlug) Probe(string) *PlaceEvidence {
	*f.calls = append(*f.calls, f.kind+".probe")
	return nil
}

// New places go to the configured plug; an existing place, a restart's
// reservation beside one, and a launch into a reserved one go to the plug its
// id belongs to, so a config flip strands no running agent (mutation: route
// Stop to the spawn plug).
func TestRoutedContainerSendsEachPlaceToItsPlug(t *testing.T) {
	var calls []string
	r := routedContainer{tmux: fakePlug{"tmux", &calls}, rex: fakePlug{"rex", &calls}}
	r.spawn = r.rex
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	_, _ = r.Reserve(SpawnConfig{})
	_, _ = r.Reserve(SpawnConfig{SameWindow: true, TargetPane: "%3"})
	_, _ = r.Reserve(SpawnConfig{CircleBoundary: proto.CircleBoundaryWindow, TargetPane: "@7"})
	_, _ = r.Launch(SpawnConfig{})
	_, _ = r.Launch(SpawnConfig{Reserved: &PanePlacement{PaneID: "%3"}})
	_, _ = r.Launch(SpawnConfig{CircleBoundary: proto.CircleBoundaryWindow, TargetPane: "@7"})
	r.Stop("%3")
	r.Stop(block)
	r.Probe("%3")
	r.Probe(block)
	r.Probe("window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c")
	want := []string{"rex.reserve", "tmux.reserve", "tmux.reserve", "rex.launch", "tmux.launch", "tmux.launch", "tmux.stop", "rex.stop", "tmux.probe", "rex.probe", "rex.probe"}
	if len(calls) != len(want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls %v, want %v", calls, want)
		}
	}
	if NewContainer("").Kind() != "tmux" || NewContainer("rex").Kind() != "rex" {
		t.Fatal("NewContainer picked the wrong spawn plug")
	}
}

// The rex plug never touches a tmux id, so a misrouted call fails closed: a
// window circle with a tmux target is refused, not opened as a new tab.
func TestRexPlugRefusesWhatIsNotItsOwn(t *testing.T) {
	if _, err := (rexContainer{}).Reserve(SpawnConfig{CircleBoundary: proto.CircleBoundaryWindow, TargetPane: "@7"}); err == nil {
		t.Fatal("rex reserved a tmux window's circle")
	}
	if (rexContainer{}).Stop("%3") || (rexContainer{}).Probe("%3") != nil {
		t.Fatal("rex acted on a tmux pane id")
	}
}

// A spawned mark proves its place only within the server life it was made
// in: once the server restarted (a rex server restores the block id with a
// login shell, a tmux server reuses the pane id), the mark is dropped
// (mutation: keep the mark whatever the epoch).
func TestASpawnedMarkEndsWithItsServer(t *testing.T) {
	var epoch float64
	own := NewFileOwnership("test-host", func(string) *PlaceEvidence { return &PlaceEvidence{Kind: "tmux", PlaceID: "%7", Epoch: epoch} })
	pane := LocalPane("%7")
	own.MarkSpawned(pane)
	if !own.IsSpawned(pane) {
		t.Fatal("a fresh mark on an unknown epoch did not prove its place")
	}
	epoch = float64(time.Now().Add(-time.Hour).Unix())
	if !own.IsSpawned(pane) {
		t.Fatal("a mark made after the server started did not prove its place")
	}
	epoch = float64(time.Now().Add(time.Second).Unix())
	if own.IsSpawned(pane) {
		t.Fatal("a mark from before the server restarted still proves the place")
	}
	epoch = 0
	if own.IsSpawned(pane) {
		t.Fatal("a dropped mark came back")
	}
}
