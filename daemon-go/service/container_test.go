package service

import (
	"slices"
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
func (f fakePlug) Probe(proto.Pane) (*PlaceEvidence, error) {
	*f.calls = append(*f.calls, f.kind+".probe")
	return nil, nil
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
	_, _ = r.Probe(proto.Pane{ID: "%3"})
	_, _ = r.Probe(proto.Pane{ID: block})
	_, _ = r.Probe(proto.Pane{ID: "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"})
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
	if ev, _ := (rexContainer{}).Probe(proto.Pane{ID: "%3"}); (rexContainer{}).Stop("%3") || ev != nil {
		t.Fatal("rex acted on a tmux pane id")
	}
}

// A tmux mark proves its pane by being there, as before rex, without a probe.
// A rex block's mark proves it only on a conclusive probe under the server
// instance it was spawned in: a restarted server restores the block under its
// id with another process in it, and a probe rex did not answer cannot tell
// the two apart (Codex review of #1487, round 5).
func TestASpawnedMarkEndsWithItsServer(t *testing.T) {
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	const spawnedUnder = 1797500000.25
	probes := 0
	var seen *PlaceEvidence
	own := NewFileOwnership("test-host", func(place proto.Pane) (*PlaceEvidence, error) { probes++; return seen, nil })
	own.local = func(id string) proto.Pane { return proto.Pane{Socket: "test-server", ID: id} }

	tmux := own.local("%7")
	own.MarkSpawned(tmux, 0)
	if !own.IsSpawned(tmux) || probes != 0 {
		t.Fatalf("a tmux mark: spawned %v after %d probes, want proven without a probe", own.IsSpawned(tmux), probes)
	}

	rex := own.local(block)
	own.MarkSpawned(rex, spawnedUnder)
	for _, c := range []struct {
		name string
		ev   *PlaceEvidence
		want bool
	}{
		{"the instance it was spawned under", &PlaceEvidence{Kind: "rex", PlaceID: block, Epoch: spawnedUnder}, true},
		{"no answer from rex", nil, false},
		{"a restarted server", &PlaceEvidence{Kind: "rex", PlaceID: block, Epoch: spawnedUnder + 60}, false},
		{"no instance", &PlaceEvidence{Kind: "rex", PlaceID: block}, false},
	} {
		seen = c.ev
		if got := own.IsSpawned(rex); got != c.want {
			t.Errorf("%s: spawned %v, want %v", c.name, got, c.want)
		}
	}
	seen = &PlaceEvidence{Kind: "rex", PlaceID: block}
	own.MarkSpawned(rex, 0)
	if own.IsSpawned(rex) {
		t.Error("a rex mark without a server instance proves its block")
	}
}

// A rex block's ownership record proves it only under the server instance it
// was written in; a tmux record still goes by when it was written.
func TestARexRecordNeedsItsServerInstance(t *testing.T) {
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rec := OwnershipRecord{PaneID: block, ServerEpoch: 1797500000.25, CreatedAt: 1797500001}
	for _, c := range []struct {
		name string
		ev   *PlaceEvidence
		want bool
	}{
		{"the same instance", &PlaceEvidence{Epoch: 1797500000.25}, false},
		{"another instance", &PlaceEvidence{Epoch: 1797500100}, true},
		{"an earlier instance", &PlaceEvidence{Epoch: 1797400000}, true},
		{"no evidence", nil, true},
	} {
		if got := recordPredatesServer(rec, c.ev); got != c.want {
			t.Errorf("%s: stale %v, want %v", c.name, got, c.want)
		}
	}
	if !recordPredatesServer(OwnershipRecord{PaneID: block, CreatedAt: 1797500001}, &PlaceEvidence{Epoch: 1797500000.25}) {
		t.Error("a rex record with no server instance proves its block")
	}
	tmux := OwnershipRecord{PaneID: "%7", CreatedAt: 1797500001}
	if recordPredatesServer(tmux, &PlaceEvidence{Epoch: 1797500000}) || !recordPredatesServer(tmux, &PlaceEvidence{Epoch: 1797500002}) || recordPredatesServer(tmux, nil) {
		t.Error("a tmux record is no longer judged by when it was written")
	}
}

// A spawn's own container choice places it in that plug whatever
// daemon.container says; a place beside a target pane stays in the target's
// plug (#1557).
func TestASpawnChoosesItsContainer(t *testing.T) {
	var calls []string
	r := routedContainer{tmux: fakePlug{"tmux", &calls}, rex: fakePlug{"rex", &calls}}
	r.spawn = r.tmux
	_, _ = r.Reserve(SpawnConfig{Container: "rex"})
	_, _ = r.Launch(SpawnConfig{Container: "rex"})
	r.spawn = r.rex
	_, _ = r.Reserve(SpawnConfig{Container: "tmux"})
	_, _ = r.Reserve(SpawnConfig{Container: "tmux", SameWindow: true, TargetPane: "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"})
	want := []string{"rex.reserve", "rex.launch", "tmux.reserve", "rex.reserve"}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	if r.Kind() != "rex" {
		t.Fatal("a spawn's choice changed the daemon's default")
	}
}
