package hostid

import (
	"strings"
	"testing"
)

func TestASealMatchesOnlyItsOwnID(t *testing.T) {
	sealed, err := Seal("machine-a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "machine-a") {
		t.Fatalf("the sealed form %q carries the raw id", sealed)
	}
	if !Matches(sealed, "machine-a") {
		t.Error("a seal does not match its own id")
	}
	if Matches(sealed, "machine-b") {
		t.Error("a seal matches another machine's id")
	}
	again, _ := Seal("machine-a")
	if again == sealed {
		t.Error("two seals of one id are equal: no salt")
	}
	for _, bad := range []string{"", "v1:zz:00", "v2:00:00", "garbage"} {
		if Matches(bad, "machine-a") {
			t.Errorf("unreadable seal %q matched", bad)
		}
	}
}

// This machine's own id, where the platform has one, reads the same twice.
func TestThisMachinesIDIsStable(t *testing.T) {
	a, err := raw()
	if err != nil {
		t.Skip("no machine id on this platform:", err)
	}
	if b, _ := raw(); a == "" || a != b {
		t.Fatalf("machine id unstable or empty")
	}
}

func TestAnUninitializedMachineIDIsNotAnID(t *testing.T) {
	for id, ok := range map[string]bool{"0123456789abcdef0123456789abcdef": true, "uninitialized": false, "": false, "0123456789ABCDEF0123456789ABCDEF": false} {
		if machineID.MatchString(id) != ok {
			t.Errorf("machine-id %q valid=%v, want %v", id, !ok, ok)
		}
	}
}
