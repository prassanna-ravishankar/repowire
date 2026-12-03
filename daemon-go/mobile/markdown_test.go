package mobile

import (
	"context"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTelegramMarkdown(t *testing.T) {
	cases := map[string]string{
		"**bold** and *it* and `a<b>` & ~~gone~~":                  "<b>bold</b> and <i>it</i> and <code>a&lt;b&gt;</code> &amp; <s>gone</s>",
		"see [the PR](https://x.io/pull/1?a=1&b=2)":                `see <a href="https://x.io/pull/1?a=1&amp;b=2">the PR</a>`,
		"![chart](https://x.io/c.png) and ![](https://x.io/d.png)": `<a href="https://x.io/c.png">chart</a> and <a href="https://x.io/d.png">https://x.io/d.png</a>`,
		"keep snake_case_names and 2*3*4":                          "keep snake_case_names and 2<i>3</i>4",
		"_word_ stays italic":                                      "<i>word</i> stays italic",
		"## Heading **x**":                                         "<b>Heading <b>x</b></b>",
		"- one\n- **two**\n  - nested\n3. three":                   "• one\n• <b>two</b>\n  • nested\n3. three",
		"> quoted <b>\n> more":                                     "<blockquote>quoted &lt;b&gt;\nmore</blockquote>",
		"```go\nif a < b {}\n```":                                  "<pre>if a &lt; b {}</pre>",
		"a | b\nno table here":                                     "a | b\nno table here",
		"para one\n\npara two":                                     "para one\n\npara two",
		"line one\nline two\n**three**\nfour":                      "line one\nline two\n<b>three</b>\nfour",
		"unclosed **bold and `tick":                                "unclosed **bold and `tick",
	}
	for in, want := range cases {
		var got []string
		for _, b := range mdBlocks(in) {
			got = append(got, telegramStyle.render(b))
		}
		if g := strings.Join(got, "\n"); g != want {
			t.Errorf("%q\n got  %q\n want %q", in, g, want)
		}
	}
}

// A table has no Telegram or Slack form: it goes monospace, as typed. It
// runs to the next blank line, as GFM (and so the web) reads it: a line
// after it with no blank between is one of its rows.
func TestTablesAreMonospace(t *testing.T) {
	if blocks := mdBlocks("| a | b |\n|---|---|\n| 1 | 2 |\nafter"); len(blocks) != 1 || len(blocks[0].lines) != 4 {
		t.Fatalf("a line right after a table = %+v", blocks)
	}
	in := "Results:\n| test | ok |\n|------|----|\n| a<b  | ✓  |\n\nafter"
	blocks := mdBlocks(in)
	if len(blocks) != 4 || blocks[1].kind != "table" || len(blocks[1].lines) != 3 || blocks[3].lines[0] != "after" {
		t.Fatalf("blocks = %+v", blocks)
	}
	if got := telegramStyle.render(blocks[1]); got != "<pre>| test | ok |\n|------|----|\n| a&lt;b  | ✓  |</pre>" {
		t.Fatalf("telegram table = %q", got)
	}
	if got := slackStyle.render(blocks[1]); got != "```\n| test | ok |\n|------|----|\n| a&lt;b  | ✓  |\n```" {
		t.Fatalf("slack table = %q", got)
	}
}

func TestSlackMarkdown(t *testing.T) {
	cases := map[string]string{
		"**bold** and *it* and `x` ~~y~~":   "*bold* and _it_ and `x` ~y~",
		"[a|b](https://x.io/q?a=1|2) <tag>": "<https://x.io/q?a=1%7C2|a|b> &lt;tag&gt;",
		"# Title":                           "*Title*",
		"> one\n> two":                      "> one\n> two",
		"* item":                            "• item",
		"![alt](https://x.io/i.png)":        "<https://x.io/i.png|alt>",
	}
	for in, want := range cases {
		var got []string
		for _, b := range mdBlocks(in) {
			got = append(got, slackStyle.render(b))
		}
		if g := strings.Join(got, "\n"); g != want {
			t.Errorf("%q\n got  %q\n want %q", in, g, want)
		}
	}
}

// A long body splits between blocks, never inside a tag; a block longer
// than a message is cut by lines into blocks of its own kind. Every chunk
// keeps the plain text it came from.
func TestChunksNeverSplitATag(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 60; i++ {
		b.WriteString("**bold line** with `code` and <angle>\n\n")
	}
	b.WriteString("```\n" + strings.Repeat("x <y> & z\n", 400) + "```\n")
	chunks := mdChunks(telegramStyle, "<b>@bob</b>", "@bob", b.String(), 1000)
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c.rich); n > 1000 {
			t.Fatalf("chunk %d is %d runes", i, n)
		}
		for _, tag := range []string{"b", "code", "pre"} {
			if strings.Count(c.rich, "<"+tag+">") != strings.Count(c.rich, "</"+tag+">") {
				t.Fatalf("chunk %d splits <%s>: %q", i, tag, c.rich)
			}
		}
		if c.plain == "" {
			t.Fatalf("chunk %d has no plain text", i)
		}
	}
	if !strings.HasPrefix(chunks[0].rich, "<b>@bob</b>\n") || !strings.HasPrefix(chunks[0].plain, "@bob\n") {
		t.Fatalf("header = %q / %q", chunks[0].rich[:20], chunks[0].plain[:10])
	}
	if one := mdChunks(telegramStyle, "h", "h", "", 1000); len(one) != 1 || one[0].rich != "h" {
		t.Fatalf("empty body = %+v", one)
	}
}

// An inbox push goes as Telegram HTML; a chunk Telegram refuses ("can't
// parse entities") goes once more as the plain text the agent wrote.
func TestTelegramPushRendersAndFallsBack(t *testing.T) {
	refuse := true
	api := newFakeTelegramAPI(t, func(n int, call telegramCall) string {
		if call.method == "sendMessage" && call.payload["parse_mode"] == "HTML" && refuse {
			refuse = false
			return `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: unclosed tag"}`
		}
		return ""
	})
	bot, _ := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	item := map[string]any{"id": "inb-1", "kind": "notify", "from": "bob", "text": "**done**\nsee `x<y>`"}
	if _, err := bot.pushInboxItem(context.Background(), item, ""); err != nil {
		t.Fatal(err)
	}
	sent := api.sent()
	if len(sent) != 2 {
		t.Fatalf("sends = %d", len(sent))
	}
	if sent[0].payload["text"] != "@bob\n<b>done</b>\nsee <code>x&lt;y&gt;</code>" || sent[0].payload["parse_mode"] != "HTML" {
		t.Fatalf("first send = %+v", sent[0].payload)
	}
	if sent[1].payload["text"] != "@bob\n**done**\nsee `x<y>`" || sent[1].payload["parse_mode"] != nil {
		t.Fatalf("plain resend = %+v", sent[1].payload)
	}
	if _, err := bot.pushInboxItem(context.Background(), item, ""); err != nil || len(api.sent()) != 3 {
		t.Fatalf("a second push resends nothing: %v, %d sends", err, len(api.sent()))
	}
}

// Only http, https and mailto become links, as on the web and in the app;
// any other scheme shows its label (or the url) as text.
func TestLinksOpenOnlySafeSchemes(t *testing.T) {
	cases := map[string]string{
		"[run](javascript:void0)":                      "run",
		"[a script](javascript:alert(1)) after":        "a script after",
		"[f](file:///etc/passwd) and [t](tg:x)":        "f and t",
		"[mail](mailto:a@b.co)":                        `<a href="mailto:a@b.co">mail</a>`,
		"[docs](https://x.io/a_(b))":                   `<a href="https://x.io/a_(b)">docs</a>`,
		"<mailto:team@example.com> and <https://x.io>": `<a href="mailto:team@example.com">mailto:team@example.com</a> and <a href="https://x.io">https://x.io</a>`,
		"<javascript:alert(1)> <tg:resolve>":           "javascript:alert(1) tg:resolve",
		"![](javascript:x)":                            "javascript:x",
		"a <b>tag</b>":                                 "a &lt;b&gt;tag&lt;/b&gt;",
	}
	for in, want := range cases {
		if got := telegramStyle.inline(in); got != want {
			t.Errorf("%q\n got  %q\n want %q", in, got, want)
		}
	}
	if got := slackStyle.inline("[x](javascript:void0) <tg:y> <https://x.io>"); got != "x tg:y <https://x.io|https://x.io>" {
		t.Errorf("slack = %q", got)
	}
}

// Indented code is code: verbatim, its * and _ untouched. A rule and task
// boxes render as the clients show them.
func TestIndentedCodeRulesAndTasks(t *testing.T) {
	in := "Text:\n\n    a * b _c_ <d>\n    second\n\nafter\n\n---\n\n- [ ] todo\n- [x] done"
	var got []string
	for _, b := range mdBlocks(in) {
		got = append(got, telegramStyle.render(b))
	}
	want := "Text:\n\n<pre>a * b _c_ &lt;d&gt;\nsecond</pre>\n\nafter\n\n──────────\n\n☐ todo\n☑ done"
	if g := strings.Join(got, "\n"); g != want {
		t.Fatalf("got  %q\nwant %q", g, want)
	}
	// A paragraph's indented continuation stays the paragraph.
	if blocks := mdBlocks("para\n    still para"); len(blocks) != 1 || blocks[0].kind != "para" {
		t.Fatalf("continuation = %+v", blocks)
	}
}

// The shared GFM sample (testdata/markdown, the one the web and the app
// test against) renders to the reviewed Telegram and Slack output.
func TestGFMSample(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/markdown/gfm-sample.md")
	if err != nil {
		t.Fatal(err)
	}
	for file, st := range map[string]mdStyle{"gfm-sample.telegram.html": telegramStyle, "gfm-sample.slack.txt": slackStyle} {
		want, err := os.ReadFile("../../testdata/markdown/" + file)
		if err != nil {
			t.Fatal(err)
		}
		chunks := mdChunks(st, "", "", string(raw), 1<<20)
		if len(chunks) != 1 || chunks[0].rich != string(want) {
			t.Errorf("%s differs:\n%s", file, chunks[0].rich)
		}
	}
}

// A paragraph underlined with === or --- is a heading (GFM setext); ---
// after a blank line is still a rule, and === alone is text.
func TestSetextHeadings(t *testing.T) {
	cases := map[string]string{
		"Title\n=====\nbody":   "<b>Title</b>\nbody",
		"Two line\ntitle\n---": "<b>Two line title</b>",
		"para\n\n---":          "para\n\n──────────",
		"===":                  "===",
		"- [ ] a\n1. [x] b":    "☐ a\n1. ☑ b",
	}
	for in, want := range cases {
		var got []string
		for _, b := range mdBlocks(in) {
			got = append(got, telegramStyle.render(b))
		}
		if g := strings.Join(got, "\n"); g != want {
			t.Errorf("%q\n got  %q\n want %q", in, g, want)
		}
	}
}

// Edges goldmark decides: a link reference resolves and its definition
// shows nothing (but stays in the plain form); an empty fence ends where it
// closes; a quote keeps its blank line; escapes and entities read as their
// character; a fence that never closes runs to the end.
func TestMarkdownEdges(t *testing.T) {
	cases := map[string]string{
		"see [docs][d]\n\n[d]: https://x.io/d": `see <a href="https://x.io/d">docs</a>`,
		"[x]: https://x.io\n# Head":            "<b>Head</b>",
		"```\n```\nafter":                      "<pre></pre>\nafter",
		"> a\n>\n> b":                          "<blockquote>a\n\nb</blockquote>",
		"a\\*b\\* &amp; &lt;c&gt; &#169;":      "a*b* &amp; &lt;c&gt; ©",
		"`a\\*b &amp;`":                        "<code>a\\*b &amp;amp;</code>",
		"```go\nunclosed\nfence":               "<pre>unclosed\nfence</pre>",
		"- a\n\n- b":                           "• a\n\n• b",
		"1) one\n2) two":                       "1) one\n2) two",
		"- item\n  > quoted":                   "• item\n  <blockquote>quoted</blockquote>",
	}
	for in, want := range cases {
		c := mdChunks(telegramStyle, "", "", in, 4096)
		if len(c) != 1 || c[0].rich != want {
			t.Errorf("%q\n got  %q\n want %q", in, c[0].rich, want)
		}
		if c[0].plain != in {
			t.Errorf("%q plain = %q", in, c[0].plain)
		}
	}
}

// Any body renders without a panic, every chunk's Telegram tags balance,
// and a body with words keeps a plain form.
func FuzzMarkdown(f *testing.F) {
	sample, _ := os.ReadFile("../../testdata/markdown/gfm-sample.md")
	for _, seed := range []string{string(sample), "```\n```\nafter", "> a\n>\n> b", "[d]: x\n# h", "- [ ] a\n1. [x] b", "Title\n===", "| a |\n|---|\n| 1 |\nafter", "    code\n\n---"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body string) {
		for _, c := range mdChunks(telegramStyle, "", "", body, 500) {
			for _, tag := range []string{"b", "i", "s", "code", "pre", "blockquote"} {
				if strings.Count(c.rich, "<"+tag+">") != strings.Count(c.rich, "</"+tag+">") {
					t.Fatalf("unbalanced <%s> in %q from %q", tag, c.rich, body)
				}
			}
			if strings.TrimSpace(body) != "" && c.plain == "" && c.rich != "" {
				t.Fatalf("no plain form for %q", body)
			}
		}
		mdChunks(slackStyle, "", "", body, 500)
	})
}
