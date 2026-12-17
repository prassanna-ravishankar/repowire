package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/hostid"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/state"
)

func onMachine(t *testing.T, id string, err error) {
	t.Helper()
	was := hostid.Raw
	hostid.Raw = func() (string, error) { return id, err }
	t.Cleanup(func() { hostid.Raw = was })
}

func guardStore(t *testing.T) (*state.Store, string) {
	t.Helper()
	dir := t.TempDir()
	return statetest.NewStore(t, filepath.Join(dir, "state.db")), dir
}

// The upgrade (#1407): an install that predates the guard has an install id
// and no recorded machine. Its first start records this machine, keeps the
// install id, and never refuses the relay.
func TestAnUpgradedInstallRecordsItsMachineAndKeepsTheRelay(t *testing.T) {
	ctx := context.Background()
	store, dir := guardStore(t)
	epoch, _ := store.StoreEpoch(ctx)
	onMachine(t, "machine-a", nil)
	if got := hostGuard(ctx, store, dir); got != "" {
		t.Fatalf("first start on the new version refused: %s", got)
	}
	if again, _ := store.StoreEpoch(ctx); again != epoch {
		t.Fatalf("install id changed on upgrade: %s -> %s", epoch, again)
	}
	sealed, _ := store.HostFingerprint(ctx)
	if !hostid.Matches(sealed, "machine-a") || strings.Contains(sealed, "machine-a") {
		t.Fatalf("recorded %q, want a seal of this machine without its raw id", sealed)
	}
	if got := hostGuard(ctx, store, dir); got != "" {
		t.Fatalf("the same machine's next start refused: %s", got)
	}
}

// A copy on another machine is refused the relay, with both fixes named.
func TestACopiedStateDirectoryIsRefusedTheRelay(t *testing.T) {
	ctx := context.Background()
	store, dir := guardStore(t)
	onMachine(t, "machine-a", nil)
	hostGuard(ctx, store, dir)
	onMachine(t, "machine-b", nil)
	got := hostGuard(ctx, store, dir)
	if !strings.Contains(got, "--new-machine") || !strings.Contains(got, "--replace-machine") {
		t.Fatalf("copy answered %q, want a refusal naming both fixes", got)
	}
	if strings.Contains(got, "machine-a") || strings.Contains(got, "machine-b") {
		t.Fatalf("the refusal carries a raw machine id: %s", got)
	}
}

// A machine whose id cannot be read is not guarded, and nothing is recorded.
func TestAMachineWithoutAnIDIsNotGuarded(t *testing.T) {
	ctx := context.Background()
	store, dir := guardStore(t)
	onMachine(t, "", hostid.ErrUnavailable)
	if got := hostGuard(ctx, store, dir); got != "" {
		t.Fatalf("refused without a machine id: %s", got)
	}
	if sealed, _ := store.HostFingerprint(ctx); sealed != "" {
		t.Fatalf("recorded %q without a machine id", sealed)
	}
}

func TestSetupMarkersSettleACopy(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		newEpoch bool
	}{{"new-machine", true}, {"replace-machine", false}} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx := context.Background()
			store, dir := guardStore(t)
			epoch, _ := store.StoreEpoch(ctx)
			onMachine(t, "machine-a", nil)
			hostGuard(ctx, store, dir)
			onMachine(t, "machine-b", nil)
			marker := filepath.Join(dir, hostid.AdoptFile)
			if err := os.WriteFile(marker, []byte(tc.mode+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := hostGuard(ctx, store, dir); got != "" {
				t.Fatalf("%s still refused: %s", tc.mode, got)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("marker left after it was applied: %v", err)
			}
			if again, _ := store.StoreEpoch(ctx); (again != epoch) != tc.newEpoch {
				t.Fatalf("install id %s -> %s, want renewed=%v", epoch, again, tc.newEpoch)
			}
			if sealed, _ := store.HostFingerprint(ctx); !hostid.Matches(sealed, "machine-b") {
				t.Fatal("this machine was not recorded")
			}
			if got := hostGuard(ctx, store, dir); got != "" {
				t.Fatalf("next start after %s refused: %s", tc.mode, got)
			}
		})
	}
}

// A marker that names neither fix is ignored: the copy stays refused.
func TestAnUnknownMarkerLeavesTheCopyRefused(t *testing.T) {
	ctx := context.Background()
	store, dir := guardStore(t)
	onMachine(t, "machine-a", nil)
	hostGuard(ctx, store, dir)
	onMachine(t, "machine-b", nil)
	if err := os.WriteFile(filepath.Join(dir, hostid.AdoptFile), []byte("whatever"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := hostGuard(ctx, store, dir); got == "" {
		t.Fatal("an unknown marker lifted the refusal")
	}
}
