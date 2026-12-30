package hub

import (
	"strings"
	"testing"
)

var readAddressSeeds = []string{
	"", "*", "@", "@*", "*@alpha", "@*@alpha", "@alpha", "bob", "@bob", "@@bob",
	"bob@alpha", "@bob@alpha", "bob@alpha@alpha", "@bob@alpha@alpha", "bob@beta", "@bob@beta",
	"circle:proj", "@circle:proj", "human", "@human", "bob@", "@bob@", "alpha@alpha",
	"bob@beta@alpha", "@bob@beta@alpha", "@alpha@alpha",
}

func TestReadAddress(t *testing.T) {
	for to, want := range map[string]string{
		"@bob": "bob", "@@bob": "bob", "bob@alpha": "bob", "@bob@alpha": "bob", "@bob@beta": "bob@beta",
		"@": "@", "@*": "@*", "*@alpha": "*@alpha", "@*@alpha": "@*@alpha", "bob@alpha@alpha": "bob@alpha@alpha",
		"*": "*", "": "",
		"bob@beta@alpha": "bob@beta@alpha", "@bob@beta@alpha": "@bob@beta@alpha",
	} {
		if got := readAddress(to, "alpha"); got != want {
			t.Errorf("readAddress(%q) = %q, want %q", to, got, want)
		}
	}
}

// targetMachine is the machine an address names, as remoteAddress splits
// it: what follows its last "@", when a name comes before it; "" for a name
// with no machine.
func targetMachine(address string) string {
	at := strings.LastIndex(address, "@")
	if at <= 0 || at == len(address)-1 {
		return ""
	}
	return address[at+1:]
}

// Reading an address twice changes nothing; only the literal input is no
// recipient or everyone; and reading never changes which machine an address
// targets: what it reads as names this machine (or none), or the machine
// the address itself names last (#1465).
func FuzzReadAddress(f *testing.F) {
	for _, seed := range readAddressSeeds {
		f.Add(seed, "alpha")
		f.Add(seed, "")
	}
	f.Fuzz(func(t *testing.T, to, self string) {
		once := readAddress(to, self)
		if twice := readAddress(once, self); twice != once {
			t.Fatalf("readAddress(%q, %q): %q, then %q", to, self, once, twice)
		}
		if (once == "" || once == "*") && once != to {
			t.Fatalf("readAddress(%q, %q) = %q", to, self, once)
		}
		if m := targetMachine(once); once != to && m != "" && m != self && m != targetMachine(to) {
			t.Fatalf("readAddress(%q, %q) = %q targets %q, not %q", to, self, once, m, targetMachine(to))
		}
	})
}
