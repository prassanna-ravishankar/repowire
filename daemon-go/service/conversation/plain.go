package conversation

import (
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// A message's one-line preview is what it says without the markup that
// formats it, the rule the web's plainPreview (web/app/dashboard/lib/
// plain.ts) follows, from a real parse so code keeps every character: text
// and code as written, an image's alt text (else its URL), raw HTML as its
// source, a task box dropped; blocks, cells, rows, items and line breaks read
// as spaces. Bridges and the CLI show it as is.

var plainParser = goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()

// plainMarkdown is text's words as plain text (see above), whitespace not yet
// flattened.
func plainMarkdown(src string) string {
	source := []byte(src)
	doc := plainParser.Parse(text.NewReader(source))
	var b strings.Builder
	plainWords(doc, source, &b)
	return b.String()
}

func plainWords(n ast.Node, source []byte, b *strings.Builder) {
	switch v := n.(type) {
	case *ast.Text:
		b.Write(v.Segment.Value(source))
		if v.SoftLineBreak() || v.HardLineBreak() {
			b.WriteByte(' ')
		}
		return
	case *ast.String:
		b.Write(v.Value)
		return
	case *ast.CodeSpan:
		for c := v.FirstChild(); c != nil; c = c.NextSibling() {
			if t, ok := c.(*ast.Text); ok {
				b.Write(t.Segment.Value(source))
			} else if s, ok := c.(*ast.String); ok {
				b.Write(s.Value)
			}
		}
		return
	case *ast.FencedCodeBlock, *ast.CodeBlock, *ast.HTMLBlock:
		lines := n.Lines()
		for i := 0; i < lines.Len(); i++ {
			seg := lines.At(i)
			b.Write(seg.Value(source))
		}
		if h, ok := n.(*ast.HTMLBlock); ok && h.HasClosure() {
			b.Write(h.ClosureLine.Value(source))
		}
		b.WriteByte(' ')
		return
	case *ast.RawHTML:
		for i := 0; i < v.Segments.Len(); i++ {
			seg := v.Segments.At(i)
			b.Write(seg.Value(source))
		}
		return
	case *ast.Image:
		var alt strings.Builder
		for c := v.FirstChild(); c != nil; c = c.NextSibling() {
			plainWords(c, source, &alt)
		}
		if strings.TrimSpace(alt.String()) != "" {
			b.WriteString(alt.String())
		} else {
			b.Write(v.Destination)
		}
		return
	case *ast.AutoLink:
		b.Write(v.Label(source))
		return
	case *ast.ThematicBreak:
		b.WriteByte(' ')
		return
	case *extast.TaskCheckBox:
		return
	}
	// Inside a paragraph, heading or cell the words run on; between blocks
	// (and cells, rows, items) a space.
	runOn := plainPhrasing(n)
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		plainWords(c, source, b)
		if !runOn {
			b.WriteByte(' ')
		}
	}
}

func plainPhrasing(n ast.Node) bool {
	switch n.(type) {
	case *ast.Paragraph, *ast.TextBlock, *ast.Heading, *extast.TableCell, *ast.Emphasis, *ast.Link, *extast.Strikethrough:
		return true
	}
	return false
}
