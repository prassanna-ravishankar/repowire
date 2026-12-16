package hub

import "testing"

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

// Reading an address twice changes nothing, and only the literal input is
// no recipient or everyone (#1465).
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
	})
}
