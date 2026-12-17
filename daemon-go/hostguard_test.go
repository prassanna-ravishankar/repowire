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
	db := filepath.Join(t.TempDir(), "state.db")
	return statetest.NewStore(t, db), db
}

// A copy of machine-a's state on machine-b, refused; the copy runs as
// "b-host" unless a test says otherwise.
func copiedTo(t *testing.T) (*state.Store, string) {
	t.Helper()
	store, db := guardStore(t)
	onMachine(t, "machine-a", nil)
	hostGuard(context.Background(), store, db, "a-host", "a-host")
	onMachine(t, "machine-b", nil)
	return store, db
}

// The upgrade (#1407): an install that predates the guard has an install id
// and no recorded machine. Its first start records this machine, keeps the
// install id, and never refuses the relay.
func TestAnUpgradedInstallRecordsItsMachineAndKeepsTheRelay(t *testing.T) {
	ctx := context.Background()
	store, db := guardStore(t)
	epoch, _ := store.StoreEpoch(ctx)
	onMachine(t, "machine-a", nil)
	if got := hostGuard(ctx, store, db, "a-host", "a-host"); got != "" {
		t.Fatalf("first start on the new version refused: %s", got)
	}
	if again, _ := store.StoreEpoch(ctx); again != epoch {
		t.Fatalf("install id changed on upgrade: %s -> %s", epoch, again)
	}
	sealed, _ := store.HostFingerprint(ctx)
	if !hostid.Matches(sealed, "machine-a") || strings.Contains(sealed, "machine-a") {
		t.Fatalf("recorded %q, want a seal of this machine without its raw id", sealed)
	}
	if got := hostGuard(ctx, store, db, "a-host", "a-host"); got != "" {
		t.Fatalf("the same machine's next start refused: %s", got)
	}
}

// A copy on another machine is refused the relay, with both fixes named.
func TestACopiedStateDirectoryIsRefusedTheRelay(t *testing.T) {
	store, db := copiedTo(t)
	got := hostGuard(context.Background(), store, db, "b-host", "a-host")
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
	store, db := guardStore(t)
	onMachine(t, "", hostid.ErrUnavailable)
	if got := hostGuard(ctx, store, db, "a-host", ""); got != "" {
		t.Fatalf("refused without a machine id: %s", got)
	}
	if sealed, _ := store.HostFingerprint(ctx); sealed != "" {
		t.Fatalf("recorded %q without a machine id", sealed)
	}
}

func TestSetupRequestsSettleACopy(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		newEpoch bool
	}{{hostid.NewMachine, true}, {hostid.ReplaceMachine, false}} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx := context.Background()
			store, db := copiedTo(t)
			epoch, _ := store.StoreEpoch(ctx)
			if err := hostid.WriteAdopt(db, tc.mode); err != nil {
				t.Fatal(err)
			}
			if got := hostGuard(ctx, store, db, "b-host", "a-host"); got != "" {
				t.Fatalf("%s still refused: %s", tc.mode, got)
			}
			if _, err := os.Stat(hostid.AdoptPath(db)); !os.IsNotExist(err) {
				t.Fatalf("request left after it was applied: %v", err)
			}
			if again, _ := store.StoreEpoch(ctx); (again != epoch) != tc.newEpoch {
				t.Fatalf("install id %s -> %s, want renewed=%v", epoch, again, tc.newEpoch)
			}
			if sealed, _ := store.HostFingerprint(ctx); !hostid.Matches(sealed, "machine-b") {
				t.Fatal("this machine was not recorded")
			}
			if got := hostGuard(ctx, store, db, "b-host", "b-host"); got != "" {
				t.Fatalf("next start after %s refused: %s", tc.mode, got)
			}
		})
	}
}

// A request whose file outlived its applying (the daemon stopped before
// removing it) is not applied again: one new install id, not two.
func TestANewMachineRequestIsAppliedOnce(t *testing.T) {
	ctx := context.Background()
	store, db := copiedTo(t)
	if err := hostid.WriteAdopt(db, hostid.NewMachine); err != nil {
		t.Fatal(err)
	}
	request, _ := os.ReadFile(hostid.AdoptPath(db))
	hostGuard(ctx, store, db, "b-host", "a-host")
	epoch, _ := store.StoreEpoch(ctx)
	if err := os.WriteFile(hostid.AdoptPath(db), request, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := hostGuard(ctx, store, db, "b-host", "b-host"); got != "" {
		t.Fatalf("the replayed request refused: %s", got)
	}
	if again, _ := store.StoreEpoch(ctx); again != epoch {
		t.Fatalf("a replayed request renewed the install id again: %s -> %s", epoch, again)
	}
	if _, err := os.Stat(hostid.AdoptPath(db)); !os.IsNotExist(err) {
		t.Fatal("the replayed request's file was left")
	}
}

// A new machine still named as the one it was copied from is not adopted:
// the relay would take it for that machine. The request waits, the install
// id stays, and the refusal says to rename.
func TestANewMachineUnderTheOldNameIsNotAdopted(t *testing.T) {
	ctx := context.Background()
	store, db := copiedTo(t)
	epoch, _ := store.StoreEpoch(ctx)
	if err := hostid.WriteAdopt(db, hostid.NewMachine); err != nil {
		t.Fatal(err)
	}
	got := hostGuard(ctx, store, db, "a-host", "a-host")
	if !strings.Contains(got, "its own name") {
		t.Fatalf("answered %q, want a refusal asking for its own name", got)
	}
	if again, _ := store.StoreEpoch(ctx); again != epoch {
		t.Fatal("the install id changed under the old name")
	}
	if _, err := os.Stat(hostid.AdoptPath(db)); err != nil {
		t.Fatalf("the request did not wait: %v", err)
	}
	if got := hostGuard(ctx, store, db, "b-host", "a-host"); got != "" {
		t.Fatalf("after the rename the request still refused: %s", got)
	}
}

// A request is for its own database: another database's is not seen.
func TestARequestIsForItsOwnDatabase(t *testing.T) {
	ctx := context.Background()
	store, db := copiedTo(t)
	other := filepath.Join(filepath.Dir(db), "other.db")
	if err := hostid.WriteAdopt(other, hostid.ReplaceMachine); err != nil {
		t.Fatal(err)
	}
	if got := hostGuard(ctx, store, db, "b-host", "a-host"); got == "" {
		t.Fatal("another database's request lifted this one's refusal")
	}
	if _, err := os.Stat(hostid.AdoptPath(other)); err != nil {
		t.Fatalf("the other database's request was consumed: %v", err)
	}
}

// A request that names neither fix is ignored: the copy stays refused.
func TestAnUnknownRequestLeavesTheCopyRefused(t *testing.T) {
	store, db := copiedTo(t)
	if err := os.WriteFile(hostid.AdoptPath(db), []byte("whatever x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := hostGuard(context.Background(), store, db, "b-host", "a-host"); got == "" {
		t.Fatal("an unknown request lifted the refusal")
	}
}

// A request copied in with the state directory was another machine's
// choice: it is not applied here, and is discarded.
func TestARequestMadeOnAnotherMachineIsNotApplied(t *testing.T) {
	ctx := context.Background()
	store, db := copiedTo(t)
	onMachine(t, "machine-c", nil)
	if err := hostid.WriteAdopt(db, hostid.ReplaceMachine); err != nil {
		t.Fatal(err)
	}
	onMachine(t, "machine-b", nil)
	if got := hostGuard(ctx, store, db, "b-host", "a-host"); got == "" {
		t.Fatal("another machine's request adopted this one")
	}
	if sealed, _ := store.HostFingerprint(ctx); hostid.Matches(sealed, "machine-b") {
		t.Fatal("this machine was recorded on another machine's request")
	}
	if _, err := os.Stat(hostid.AdoptPath(db)); !os.IsNotExist(err) {
		t.Fatal("another machine's request was kept")
	}
}

// Setup run on the machine that owns the database (by mistake, or twice)
// keeps its relay link and changes nothing: the request is discarded.
func TestARequestOnTheOwnerKeepsTheRelay(t *testing.T) {
	ctx := context.Background()
	store, db := guardStore(t)
	onMachine(t, "machine-a", nil)
	hostGuard(ctx, store, db, "a-host", "a-host")
	epoch, _ := store.StoreEpoch(ctx)
	if err := hostid.WriteAdopt(db, hostid.NewMachine); err != nil {
		t.Fatal(err)
	}
	if got := hostGuard(ctx, store, db, "a-host", "a-host"); got != "" {
		t.Fatalf("the owner was refused for its own request: %s", got)
	}
	if again, _ := store.StoreEpoch(ctx); again != epoch {
		t.Fatal("the owner's install id changed")
	}
	if _, err := os.Stat(hostid.AdoptPath(db)); !os.IsNotExist(err) {
		t.Fatal("the owner's request was kept")
	}
}
