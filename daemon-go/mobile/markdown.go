package mobile

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Agents write GitHub-flavoured markdown. Telegram reads a small HTML subset
// and Slack its own mrkdwn, so the bridges convert an agent's body for the
// surface. The body is cut into blocks first and each block renders on its
// own: a message split into chunks never splits a tag, and a block keeps the
// raw lines it came from, so a chunk can always be resent as plain text.

type mdBlock struct {
	kind  string // para, heading, quote, list, code, table, rule, blank
	lines []string
}

var (
	mdFence     = regexp.MustCompile("^\\s*(```|~~~)")
	mdHeading   = regexp.MustCompile(`^\s{0,3}#{1,6}\s+`)
	mdQuote     = regexp.MustCompile(`^\s{0,3}>\s?`)
	mdListItem  = regexp.MustCompile(`^(\s*)([-*+]|\d{1,9}[.)])\s+`)
	mdTableRow  = regexp.MustCompile(`^\s*\|`)
	mdTableRule = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?\s*$`)
	mdRule      = regexp.MustCompile(`^\s{0,3}(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})$`)
	mdIndented  = regexp.MustCompile(`^(?: {4}|\t)`)
	mdSetext    = regexp.MustCompile(`^\s{0,3}(?:=+|-+)\s*$`)
)

// mdBlocks cuts text into blocks: fenced code, tables (a header row and its
// rule), headings, quotes, lists, blank lines and paragraphs.
func mdBlocks(text string) []mdBlock {
	// Blank lines before the first block and after the last carry nothing.
	text = strings.Trim(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	var out []mdBlock
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case mdFence.MatchString(line):
			fence := strings.TrimSpace(line)[:3]
			j := i + 1
			for j < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[j]), fence) {
				j++
			}
			out = append(out, mdBlock{kind: "code", lines: lines[i+1 : j]})
			i = j + 1 // past the closing fence, or the end
		case mdTableRow.MatchString(line) && i+1 < len(lines) && mdTableRule.MatchString(lines[i+1]) && strings.Contains(lines[i+1], "-"):
			j := i + 2
			for j < len(lines) && mdTableRow.MatchString(lines[j]) {
				j++
			}
			out = append(out, mdBlock{kind: "table", lines: lines[i:j]})
			i = j
		case strings.TrimSpace(line) == "":
			out = append(out, mdBlock{kind: "blank"})
			i++
		case mdHeading.MatchString(line):
			out = append(out, mdBlock{kind: "heading", lines: []string{mdHeading.ReplaceAllString(line, "")}})
			i++
		case mdRule.MatchString(line):
			out = append(out, mdBlock{kind: "rule", lines: []string{line}})
			i++
		case mdIndented.MatchString(line) && (i == 0 || strings.TrimSpace(lines[i-1]) == ""):
			// Indented code (it cannot interrupt a paragraph): verbatim, as
			// fenced code is, with its indent removed.
			j := i
			for j < len(lines) && (mdIndented.MatchString(lines[j]) || strings.TrimSpace(lines[j]) == "") {
				j++
			}
			for j > i && strings.TrimSpace(lines[j-1]) == "" {
				j--
			}
			var code []string
			for _, l := range lines[i:j] {
				code = append(code, mdIndented.ReplaceAllString(l, ""))
			}
			out = append(out, mdBlock{kind: "code", lines: code})
			i = j
		default:
			kind, match := "para", (*regexp.Regexp)(nil)
			if mdQuote.MatchString(line) {
				kind, match = "quote", mdQuote
			} else if mdListItem.MatchString(line) {
				kind, match = "list", mdListItem
			}
			j := i + 1
			setext := false
			for j < len(lines) && strings.TrimSpace(lines[j]) != "" && !mdStartsBlock(lines, j) {
				// A paragraph underlined with === or --- is a heading (GFM
				// setext), as the web and the app render it.
				if kind == "para" && mdSetext.MatchString(lines[j]) {
					setext = true
					break
				}
				if match != nil && !match.MatchString(lines[j]) && kind == "quote" {
					break
				}
				if kind == "para" && (mdQuote.MatchString(lines[j]) || mdListItem.MatchString(lines[j])) {
					break
				}
				j++
			}
			if setext {
				out = append(out, mdBlock{kind: "heading", lines: []string{strings.TrimSpace(strings.Join(lines[i:j], " "))}})
				i = j + 1
				continue
			}
			out = append(out, mdBlock{kind: kind, lines: lines[i:j]})
			i = j
		}
	}
	return out
}

// mdStartsBlock is whether line j opens a block of its own kind (a fence, a
// table or a heading) and so ends the paragraph, list or quote before it.
func mdStartsBlock(lines []string, j int) bool {
	return mdFence.MatchString(lines[j]) || mdHeading.MatchString(lines[j]) ||
		(mdTableRow.MatchString(lines[j]) && j+1 < len(lines) && mdTableRule.MatchString(lines[j+1]))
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

// render writes one block in the style. Code and tables are monospace and
// verbatim: a table has no Telegram or Slack equivalent, and reflowed pipes
// read worse than the table as typed.
func (st mdStyle) render(b mdBlock) string {
	switch b.kind {
	case "blank":
		return ""
	case "rule":
		return "──────────"
	case "code", "table":
		return st.pre(b.lines)
	case "heading":
		return st.heading(st.inline(b.lines[0]))
	case "quote":
		var lines []string
		for _, line := range b.lines {
			lines = append(lines, st.inline(mdQuote.ReplaceAllString(line, "")))
		}
		return st.quote(strings.Join(lines, "\n"))
	case "list":
		var lines []string
		for _, line := range b.lines {
			if m := mdListItem.FindStringSubmatch(line); m != nil {
				marker := m[2]
				if strings.ContainsAny(marker, "-*+") {
					marker = st.bullet
				}
				item := line[len(m[0]):]
				box := ""
				switch {
				case strings.HasPrefix(item, "[ ] "):
					box, item = "☐", item[4:]
				case strings.HasPrefix(item, "[x] "), strings.HasPrefix(item, "[X] "):
					box, item = "☑", item[4:]
				}
				switch {
				case box != "" && marker == st.bullet:
					// A task item shows its box alone, as GitHub and the web do.
					lines = append(lines, m[1]+box+" "+st.inline(item))
				case box != "":
					lines = append(lines, m[1]+marker+" "+box+" "+st.inline(item))
				default:
					lines = append(lines, m[1]+marker+" "+st.inline(item))
				}
				continue
			}
			lines = append(lines, st.inline(line))
		}
		return strings.Join(lines, "\n")
	}
	var lines []string
	for _, line := range b.lines {
		lines = append(lines, st.inline(line))
	}
	return strings.Join(lines, "\n")
}

// plain is a block as the agent wrote it, for a chunk resent without
// formatting.
func plainBlock(b mdBlock) string {
	switch b.kind {
	case "blank":
		return ""
	case "code":
		return "```\n" + strings.Join(b.lines, "\n") + "\n```"
	case "heading":
		return b.lines[0]
	}
	return strings.Join(b.lines, "\n")
}

// mdLinkTail reads "](url)" at the start of s, the url with balanced
// parentheses ("javascript:alert(1)" is one url): the url, the bytes read,
// and whether it is one.
func mdLinkTarget(s string) (url string, n int, ok bool) {
	if !strings.HasPrefix(s, "](") {
		return "", 0, false
	}
	depth := 0
	for i := 2; i < len(s); i++ {
		switch c := s[i]; {
		case c == ' ' || c == '\t' || c == '\n':
			return "", 0, false
		case c == '(':
			depth++
		case c == ')':
			if depth == 0 {
				if i == 2 {
					return "", 0, false
				}
				return s[2:i], i + 1, true
			}
			depth--
		}
	}
	return "", 0, false
}

// mdOpenable is whether a url may be a link: http, https and mailto, the
// same rule as the web (openableUrl) and the app (linkSchemes). Anything
// else (javascript:, file:, tg:, a bare path) shows as text.
func mdOpenable(url string) bool {
	lower := strings.ToLower(url)
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "mailto:")
}

var mdAutolink = regexp.MustCompile(`^<([A-Za-z][A-Za-z0-9+.-]{1,31}:[^\s<>]*)>`)

// inline renders a line's spans: `code`, **bold** and __bold__, *italic* and
// _italic_ (an underscore only at word edges, so snake_case stays as is),
// ~~strike~~, [text](url) and ![alt](url). Anything unmatched is text.
func (st mdStyle) inline(s string) string {
	var out strings.Builder
	text := func(t string) { out.WriteString(st.escape(t)) }
	for i := 0; i < len(s); {
		rest := s[i:]
		switch {
		case rest[0] == '`':
			if end := strings.IndexByte(rest[1:], '`'); end >= 0 {
				out.WriteString(st.code(rest[1 : 1+end]))
				i += end + 2
				continue
			}
		case strings.HasPrefix(rest, "!["), rest[0] == '[':
			image := rest[0] == '!'
			open := 1
			if image {
				open = 2
			}
			if close := strings.IndexByte(rest[open:], ']'); close >= 0 {
				label := rest[open : open+close]
				if url, n, ok := mdLinkTarget(rest[open+close:]); ok {
					shown := st.inline(label)
					if image && strings.TrimSpace(label) == "" {
						shown = st.escape(url)
					}
					if mdOpenable(url) {
						out.WriteString(st.link(shown, url))
					} else {
						out.WriteString(shown) // not a scheme a surface may open: the label, as text
					}
					i += open + close + n
					continue
				}
			}
		case rest[0] == '<':
			if m := mdAutolink.FindStringSubmatch(rest); m != nil {
				if mdOpenable(m[1]) {
					out.WriteString(st.link(st.escape(m[1]), m[1]))
				} else {
					out.WriteString(st.escape(m[1]))
				}
				i += len(m[0])
				continue
			}
		case strings.HasPrefix(rest, "**"), strings.HasPrefix(rest, "__"):
			if inner, n, ok := mdSpan(rest, rest[:2]); ok {
				out.WriteString(st.bold(st.inline(inner)))
				i += n
				continue
			}
		case strings.HasPrefix(rest, "~~"):
			if inner, n, ok := mdSpan(rest, "~~"); ok {
				out.WriteString(st.strike(st.inline(inner)))
				i += n
				continue
			}
		case rest[0] == '*' || rest[0] == '_':
			if rest[0] == '_' && i > 0 && mdWordRune(s[:i], true) {
				break // inside a word: snake_case
			}
			if inner, n, ok := mdSpan(rest, rest[:1]); ok && (rest[0] == '*' || i+n >= len(s) || !mdWordRune(s[i+n:], false)) {
				out.WriteString(st.italic(st.inline(inner)))
				i += n
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(rest)
		text(string(r))
		i += size
	}
	return out.String()
}

// mdSpan finds a span opened by marker at the start of s and closed by the
// next marker: its inner text, the bytes it spans, and whether it is one (a
// span is not empty and does not start or end with a space).
func mdSpan(s, marker string) (inner string, n int, ok bool) {
	end := strings.Index(s[len(marker):], marker)
	if end <= 0 {
		return "", 0, false
	}
	inner = s[len(marker) : len(marker)+end]
	if strings.TrimSpace(inner) != inner {
		return "", 0, false
	}
	return inner, len(marker)*2 + end, true
}

// mdWordRune is whether the rune at the end (last) or start of s is a letter
// or digit.
func mdWordRune(s string, last bool) bool {
	var r rune
	if last {
		r, _ = utf8.DecodeLastRuneInString(s)
	} else {
		r, _ = utf8.DecodeRuneInString(s)
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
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
		if plain == "" {
			plain = p
		} else {
			plain += "\n" + p
		}
	}
	for _, b := range mdBlocks(body) {
		for _, part := range mdFit(st, b, limit) {
			add(st.render(part), plainBlock(part))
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
// always fits on its own.
func mdFit(st mdStyle, b mdBlock, limit int) []mdBlock {
	if utf8.RuneCountInString(st.render(b)) <= limit || len(b.lines) == 0 {
		return []mdBlock{b}
	}
	piece := limit/6 - 16
	if piece < 16 {
		piece = 16
	}
	var out []mdBlock
	var cur []string
	for _, line := range b.lines {
		for _, part := range splitMessage(line, piece) {
			next := append(append([]string(nil), cur...), part)
			if len(cur) > 0 && utf8.RuneCountInString(st.render(mdBlock{kind: b.kind, lines: next})) > limit {
				out = append(out, mdBlock{kind: b.kind, lines: cur})
				next = []string{part}
			}
			cur = next
		}
	}
	if len(cur) > 0 {
		out = append(out, mdBlock{kind: b.kind, lines: cur})
	}
	return out
}
