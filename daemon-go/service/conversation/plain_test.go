package conversation

import (
	"os"
	"strings"
	"testing"
)

func plainPreview(s string) string { return strings.Join(strings.Fields(plainMarkdown(s)), " ") }

// The same cases as the web's plain.test.ts, so a preview reads the same on
// every surface.
func TestPlainMatchesTheWeb(t *testing.T) {
	cases := map[string]string{
		"Some **bold**, *italic*, __under__, _it_, ~~gone~~ and `code`.":                        "Some bold, italic, under, it, gone and code.",
		"## Status\n> quoted\n- one\n1. two\n- [x] done\n- [ ] todo":                            "Status quoted one two done todo",
		"[docs](https://repowire.io/docs) and ![diagram](https://x.y/d.png) and <mailto:a@b.c>": "docs and diagram and mailto:a@b.c",
		"```go\ngo test ./...\n```":                                 "go test ./...",
		"| a | b |\n|:--|--:|\n| 1 | 2 |":                           "a b 1 2",
		"before\n\n---\n\nafter":                                    "before after",
		"Run `cat log | grep error` then `a || b` on `src/**/*.ts`": "Run cat log | grep error then a || b on src/**/*.ts",
		"```sh\nls *.md | wc -l\n```":                               "ls *.md | wc -l",
		"raw <b>html</b> stays":                                     "raw <b>html</b> stays",
		"![](https://example.com/image.png)":                        "https://example.com/image.png",
		"![screenshot][shot]\n\n[shot]: https://example.com/s.png":  "screenshot",
		"![][shot]\n\n[shot]: https://example.com/s.png":            "https://example.com/s.png",
		"2 * 3 * 4 = 24, see peer_id and file_name":                 "2 * 3 * 4 = 24, see peer_id and file_name",
		"  one\n\n two  ":                                           "one two",
		"call `obj.__init__()` now":                                 "call obj.__init__() now",
	}
	for in, want := range cases {
		if got := plainPreview(in); got != want {
			t.Errorf("%q\n got  %q\n want %q", in, got, want)
		}
	}
	if got := Excerpt("**" + strings.Repeat("a", 300) + "**"); len([]rune(got)) != ExcerptLen || strings.Contains(got, "*") {
		t.Errorf("long excerpt = %q", got)
	}
}

// The shared GFM sample's preview is exactly the web's (the golden file is
// the web's plainPreview of the sample).
func TestPlainGFMSample(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/markdown/gfm-sample.md")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("../../../testdata/markdown/gfm-sample.plain.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := plainPreview(string(raw)); got != string(want) {
		t.Fatalf("sample preview differs from the web's:\n got  %q\n want %q", got, string(want))
	}
}
