package mobile

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Agents write GitHub-flavoured markdown. Telegram reads a small HTML subset
// and Slack its own mrkdwn, so the bridges convert an agent's body for the
// surface. The body is parsed once with goldmark (GFM) and cut into its
// top-level blocks; each block renders on its own: a message split into
// chunks never splits a tag, and a block keeps the lines it was written as,
// so a chunk can always be resent as plain text.

type mdBlock struct {
	kind  string   // para, heading, quote, list, code, table, rule, html, blank
	lines []string // the lines as written; code: its content lines
	// written is a code block's lines as written, fences included (a block
	// mdFit cut has none, and its plain form gets fences of its own).
	written []string
	refs    []parser.Reference
}

// mdParser is the daemon's one markdown parser (goldmark, as the plain
// excerpt in service/conversation uses): GFM tables, strikethrough and task
// boxes. A bare URL stays text, as the web and the app show it.
var mdParser = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.TaskList)).Parser()

func mdParse(src []byte, refs []parser.Reference) (ast.Node, parser.Context) {
	ctx := parser.NewContext()
	for _, r := range refs {
		ctx.AddReference(r)
	}
	return mdParser.Parse(text.NewReader(src), parser.WithContext(ctx)), ctx
}

// mdBlocks cuts text into its top-level blocks, each with the lines it was
// written as, and a blank block for each blank line between them.
func mdBlocks(body string) []mdBlock {
	// Blank lines before the first block and after the last carry nothing.
	body = strings.Trim(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if strings.TrimSpace(body) == "" {
		return nil
	}
	src := []byte(body)
	lines := strings.Split(body, "\n")
	starts := make([]int, len(lines))
	for i, off := 1, len(lines[0])+1; i < len(lines); i++ {
		starts[i], off = off, off+len(lines[i])+1
	}
	lineOf := func(off int) int { return sort.Search(len(starts), func(i int) bool { return starts[i] > off }) - 1 }
	blank := func(i int) bool { return strings.TrimSpace(lines[i]) == "" }

	doc, ctx := mdParse(src, nil)
	refs := ctx.References()
	var out []mdBlock
	cursor := 0
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		first, last, known := mdSpan(n)
		lo, hi := -1, -1
		if known {
			lo, hi = lineOf(first), lineOf(last)
		}
		kind := "para"
		switch n := n.(type) {
		case *ast.Heading:
			kind = "heading"
			if lo >= 0 && !strings.HasPrefix(strings.TrimSpace(lines[lo]), "#") && hi+1 < len(lines) {
				hi++ // a setext heading's underline
			}
		case *ast.Blockquote:
			kind = "quote"
		case *ast.List:
			kind = "list"
		case *extast.Table:
			kind = "table"
		case *ast.ThematicBreak:
			kind = "rule"
		case *ast.HTMLBlock:
			kind = "html"
		case *ast.CodeBlock:
			kind = "code"
		case *ast.FencedCodeBlock:
			kind = "code"
			switch {
			case n.Info != nil:
				lo = lineOf(n.Info.Segment.Start)
			case n.Lines().Len() > 0:
				lo--
			default:
				lo = -1 // an empty fence: it opens at the next written line
			}
		}
		// A block with no position of its own (a rule, an empty fence)
		// starts at the next written line; so do lines no block holds, such
		// as a link reference definition.
		next := cursor
		for next < len(lines) && blank(next) {
			next++
		}
		if lo < 0 || next < lo {
			lo = next
		}
		if hi < lo {
			hi = lo
		}
		if fenced, ok := n.(*ast.FencedCodeBlock); ok {
			// The opening fence, its content, and the closing fence when
			// there is one (an unclosed fence runs to the end).
			fence := strings.Repeat(strings.TrimSpace(lines[lo])[:1], 3)
			close := lo + fenced.Lines().Len() + 1
			hi = close - 1
			if close < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[close]), fence) {
				hi = close
			}
		}
		for i := cursor; i < lo; i++ {
			out = append(out, mdBlock{kind: "blank"})
		}
		b := mdBlock{kind: kind, lines: lines[lo : hi+1], refs: refs}
		if kind == "code" {
			b.written, b.lines = b.lines, nil
			segs := n.Lines()
			for i := 0; i < segs.Len(); i++ {
				seg := segs.At(i)
				b.lines = append(b.lines, strings.TrimRight(string(seg.Value(src)), "\n"))
			}
		}
		out = append(out, b)
		cursor = hi + 1
	}
	return out
}

// mdSpan is the first and last source byte a block's content occupies, and
// whether it has any.
func mdSpan(n ast.Node) (first, last int, ok bool) {
	first = -1
	note := func(start, stop int) {
		if stop > start {
			stop--
		}
		if first < 0 || start < first {
			first = start
		}
		if stop > last {
			last = stop
		}
	}
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if c.Type() == ast.TypeBlock {
			for i := 0; i < c.Lines().Len(); i++ {
				seg := c.Lines().At(i)
				note(seg.Start, seg.Stop)
			}
		}
		if t, isText := c.(*ast.Text); isText {
			note(t.Segment.Start, t.Segment.Stop)
		}
		return ast.WalkContinue, nil
	})
	return first, last, first >= 0
}

// mdStyle is how a surface writes each inline and block form.
type mdStyle struct {
	escape               func(string) string
	bold, italic, strike func(string) string
	code                 func(string) string // its argument is raw
	link                 func(text, url string) string
	pre                  func(lines []string) string // raw lines
	heading, quote       func(string) string
	bullet               string
}

var telegramStyle = mdStyle{
	escape: htmlEscape,
	bold:   func(s string) string { return "<b>" + s + "</b>" },
	italic: func(s string) string { return "<i>" + s + "</i>" },
	strike: func(s string) string { return "<s>" + s + "</s>" },
	code:   func(s string) string { return "<code>" + htmlEscape(s) + "</code>" },
	link: func(text, url string) string {
		return `<a href="` + strings.ReplaceAll(htmlEscape(url), `"`, "&quot;") + `">` + text + "</a>"
	},
	pre:     func(lines []string) string { return "<pre>" + htmlEscape(strings.Join(lines, "\n")) + "</pre>" },
	heading: func(s string) string { return "<b>" + s + "</b>" },
	quote:   func(s string) string { return "<blockquote>" + s + "</blockquote>" },
	bullet:  "•",
}

var slackStyle = mdStyle{
	escape: escapeSlack,
	bold:   func(s string) string { return "*" + s + "*" },
	italic: func(s string) string { return "_" + s + "_" },
	strike: func(s string) string { return "~" + s + "~" },
	code:   func(s string) string { return "`" + escapeSlack(s) + "`" },
	link: func(text, url string) string {
		return "<" + strings.NewReplacer("|", "%7C", ">", "%3E", "<", "%3C").Replace(url) + "|" + text + ">"
	},
	pre:     func(lines []string) string { return "```\n" + escapeSlack(strings.Join(lines, "\n")) + "\n```" },
	heading: func(s string) string { return "*" + s + "*" },
	quote: func(s string) string {
		return "> " + strings.ReplaceAll(s, "\n", "\n> ")
	},
	bullet: "•",
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

const mdRuleLine = "──────────"

// render writes one block in the style. Code and tables are monospace and
// verbatim: a table has no Telegram or Slack equivalent, and reflowed pipes
// read worse than the table as typed.
func (st mdStyle) render(b mdBlock) string {
	switch b.kind {
	case "blank":
		return ""
	case "rule":
		return mdRuleLine
	case "code", "table":
		return st.pre(b.lines)
	}
	src := []byte(strings.Join(b.lines, "\n"))
	doc, _ := mdParse(src, b.refs)
	return st.blocks(doc, src)
}

// inline renders a line as the surface shows it.
func (st mdStyle) inline(s string) string {
	src := []byte(s)
	doc, _ := mdParse(src, nil)
	return st.blocks(doc, src)
}

// blocks writes a container's blocks one per line, with a blank line where
// the agent left one.
func (st mdStyle) blocks(n ast.Node, src []byte) string {
	var out strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if prev := c.PreviousSibling(); prev != nil {
			out.WriteString("\n")
			if c.HasBlankPreviousLines() || mdBlankBetween(prev, c, src) {
				out.WriteString("\n")
			}
		}
		out.WriteString(st.block(c, src))
	}
	return out.String()
}

// mdBlankBetween is whether a line between two blocks is blank but for a
// container's markers ("> " in a quote), which goldmark does not count as a
// blank line.
func mdBlankBetween(prev, next ast.Node, src []byte) bool {
	_, end, ok1 := mdSpan(prev)
	start, _, ok2 := mdSpan(next)
	if !ok1 || !ok2 || start <= end {
		return false
	}
	gap := strings.Split(string(src[end:start]), "\n")
	for _, line := range gap[1 : len(gap)-1] { // whole lines only
		if strings.Trim(line, " \t>") == "" {
			return true
		}
	}
	return false
}

func (st mdStyle) block(n ast.Node, src []byte) string {
	switch n := n.(type) {
	case *ast.Heading:
		return st.heading(st.spans(n, src, " "))
	case *ast.Paragraph, *ast.TextBlock:
		return st.spans(n, src, "\n")
	case *ast.Blockquote:
		return st.quote(st.blocks(n, src))
	case *ast.List:
		return st.list(n, src)
	case *ast.FencedCodeBlock, *ast.CodeBlock, *ast.HTMLBlock:
		lines := mdLines(n, src)
		if h, isHTML := n.(*ast.HTMLBlock); isHTML {
			if h.HasClosure() {
				lines = append(lines, strings.TrimRight(string(h.ClosureLine.Value(src)), "\n"))
			}
			return st.escape(strings.Join(lines, "\n"))
		}
		return st.pre(lines)
	case *extast.Table:
		return st.pre(mdTableLines(n, src))
	case *ast.ThematicBreak:
		return mdRuleLine
	}
	return st.blocks(n, src)
}

// list writes one line per item: its marker (a bullet, or its number) and,
// for a task item, its box; a bullet task shows its box alone, as GitHub
// and the web do. An item's further lines are indented under its text.
func (st mdStyle) list(l *ast.List, src []byte) string {
	var out []string
	number := l.Start
	for item := l.FirstChild(); item != nil; item = item.NextSibling() {
		marker := st.bullet
		if l.IsOrdered() {
			marker = strconv.Itoa(number) + string(l.Marker)
			number++
		}
		if box := mdTaskBox(item); box != "" {
			if marker == st.bullet {
				marker = box
			} else {
				marker += " " + box
			}
		}
		indent := 2
		if li, ok := item.(*ast.ListItem); ok && li.Offset > 0 {
			indent = li.Offset
		}
		body := strings.ReplaceAll(st.blocks(item, src), "\n", "\n"+strings.Repeat(" ", indent))
		if item != l.FirstChild() && item.HasBlankPreviousLines() {
			out = append(out, "")
		}
		out = append(out, marker+" "+body)
	}
	return strings.Join(out, "\n")
}

func mdTaskBox(item ast.Node) string {
	if first := item.FirstChild(); first != nil {
		if box, ok := first.FirstChild().(*extast.TaskCheckBox); ok {
			if box.IsChecked {
				return "☑"
			}
			return "☐"
		}
	}
	return ""
}

// spans writes a block's inline content; soft is what a soft line break
// reads as (a newline in a paragraph, a space in a heading).
func (st mdStyle) spans(n ast.Node, src []byte, soft string) string {
	var out strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		out.WriteString(st.span(c, src, soft))
	}
	return out.String()
}

// span writes one inline. Only http, https and mailto become links, the
// same rule as the web (openableUrl) and the app (linkSchemes); anything
// else (javascript:, file:, tg:, a bare path) shows its text.
func (st mdStyle) span(n ast.Node, src []byte, soft string) string {
	switch n := n.(type) {
	case *ast.Text:
		// A backslash escape and an entity read as the character they stand
		// for, as the web and the app render them.
		value := n.Segment.Value(src)
		if !n.IsRaw() {
			value = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(value)))
		}
		out := st.escape(string(value))
		switch {
		case n.HardLineBreak():
			out += "\n"
		case n.SoftLineBreak():
			out += soft
		}
		return out
	case *ast.String:
		return st.escape(string(n.Value))
	case *ast.CodeSpan:
		return st.code(mdRawText(n, src))
	case *ast.Emphasis:
		if n.Level >= 2 {
			return st.bold(st.spans(n, src, soft))
		}
		return st.italic(st.spans(n, src, soft))
	case *extast.Strikethrough:
		return st.strike(st.spans(n, src, soft))
	case *ast.Link:
		return st.maybeLink(st.spans(n, src, soft), string(n.Destination))
	case *ast.Image:
		url := string(n.Destination)
		shown := st.spans(n, src, soft)
		if strings.TrimSpace(mdRawText(n, src)) == "" {
			shown = st.escape(url)
		}
		return st.maybeLink(shown, url)
	case *ast.AutoLink:
		return st.maybeLink(st.escape(string(n.Label(src))), string(n.URL(src)))
	case *ast.RawHTML:
		var raw strings.Builder
		for i := 0; i < n.Segments.Len(); i++ {
			seg := n.Segments.At(i)
			raw.Write(seg.Value(src))
		}
		return st.escape(raw.String())
	case *extast.TaskCheckBox:
		return "" // the list writes the box
	}
	return st.spans(n, src, soft)
}

func (st mdStyle) maybeLink(shown, url string) string {
	if mdOpenable(url) {
		return st.link(shown, url)
	}
	return shown
}

// mdOpenable is whether a url may be a link: http, https and mailto.
func mdOpenable(url string) bool {
	lower := strings.ToLower(url)
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "mailto:")
}

// mdRawText is an inline's text as written, without its markup.
func mdRawText(n ast.Node, src []byte) string {
	var out strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			out.Write(t.Segment.Value(src))
			if t.SoftLineBreak() {
				out.WriteString(" ")
			}
		}
		return ast.WalkContinue, nil
	})
	return out.String()
}

func mdLines(n ast.Node, src []byte) []string {
	var lines []string
	for i := 0; i < n.Lines().Len(); i++ {
		seg := n.Lines().At(i)
		lines = append(lines, strings.TrimRight(string(seg.Value(src)), "\n"))
	}
	return lines
}

// mdTableLines are a table's source lines, for one inside a quote or a list
// (a top-level table keeps the lines it was written as).
func mdTableLines(n ast.Node, src []byte) []string {
	first, last, ok := mdSpan(n)
	if !ok {
		return nil
	}
	for first > 0 && src[first-1] != '\n' {
		first--
	}
	for last < len(src) && src[last] != '\n' {
		last++
	}
	return strings.Split(string(src[first:last]), "\n")
}

// plainBlock is a block as the agent wrote it, for a chunk resent without
// formatting.
func plainBlock(b mdBlock) string {
	switch b.kind {
	case "blank":
		return ""
	case "code":
		if b.written != nil {
			return strings.Join(b.written, "\n")
		}
		return "```\n" + strings.Join(b.lines, "\n") + "\n```"
	}
	return strings.Join(b.lines, "\n")
}

// mdChunk is one message of a long body: rich in the surface's format, and
// plain as the agent wrote it.
type mdChunk struct{ rich, plain string }

// mdChunks renders header (already in the surface's format, plainHeader as
// text) and body into messages of at most limit runes each, whole blocks to a
// message. A block longer than limit is cut by lines, and a line longer than
// limit by runes.
func mdChunks(st mdStyle, header, plainHeader, body string, limit int) []mdChunk {
	var out []mdChunk
	rich, plain := header, plainHeader
	join := func(acc, s string) string {
		if acc == "" {
			return s
		}
		return acc + "\n" + s
	}
	add := func(r, p string) {
		sep := "\n"
		if rich == "" {
			sep = ""
		}
		if utf8.RuneCountInString(rich)+len(sep)+utf8.RuneCountInString(r) > limit && rich != "" {
			out = append(out, mdChunk{rich, plain})
			rich, plain, sep = "", "", ""
		}
		rich += sep + r
		plain = join(plain, p)
	}
	// Blank lines are written only between blocks that show something: a
	// block with nothing to show (a link reference definition) keeps its
	// text in the plain form only.
	blanks := 0
	for _, b := range mdBlocks(body) {
		for _, part := range mdFit(st, b, limit) {
			if part.kind == "blank" {
				blanks++
				continue
			}
			r := st.render(part)
			if strings.TrimSpace(r) == "" {
				for ; blanks > 0; blanks-- {
					plain = join(plain, "")
				}
				plain = join(plain, plainBlock(part))
				continue
			}
			for ; blanks > 0; blanks-- {
				if rich != "" {
					add("", "")
				}
			}
			add(r, plainBlock(part))
		}
	}
	if rich != "" || len(out) == 0 {
		out = append(out, mdChunk{rich, plain})
	}
	return out
}

// mdFit cuts a block that renders longer than limit into blocks of the same
// kind that each fit, measured as rendered (escaping can grow a line up to
// five times, & to &amp;). A line is cut by runes first so that one piece
// always fits on its own. Each block takes the most pieces that fit, found by
// galloping and then halving, so a long body costs a few renders per message
// rather than one per line.
func mdFit(st mdStyle, b mdBlock, limit int) []mdBlock {
	fits := func(lines []string) bool {
		return utf8.RuneCountInString(st.render(mdBlock{kind: b.kind, lines: lines, refs: b.refs})) <= limit
	}
	if len(b.lines) == 0 || fits(b.lines) {
		return []mdBlock{b}
	}
	piece := limit/6 - 16
	if piece < 16 {
		piece = 16
	}
	var parts []string
	for _, line := range b.lines {
		parts = append(parts, splitMessage(line, piece)...)
	}
	var out []mdBlock
	for i := 0; i < len(parts); {
		rest := len(parts) - i
		n := 1 // one piece always goes, fitting or not
		for 2*n <= rest && fits(parts[i:i+2*n]) {
			n *= 2
		}
		for lo, hi := n, min(2*n, rest); lo < hi; {
			mid := (lo + hi + 1) / 2
			if fits(parts[i : i+mid]) {
				lo, n = mid, mid
			} else {
				hi = mid - 1
			}
		}
		out = append(out, mdBlock{kind: b.kind, lines: parts[i : i+n], refs: b.refs})
		i += n
	}
	return out
}
