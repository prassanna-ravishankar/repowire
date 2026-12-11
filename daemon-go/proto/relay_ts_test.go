package proto

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// relayTSPath is relay-native's copy of the relay protocol, generated from
// relay.go. Regenerate with: UPDATE_RELAY_TS=1 go test ./proto -run TestRelayTS
var relayTSPath = filepath.Join("..", "..", "relay-native", "src", "proto.gen.ts")

func TestRelayTSMatchesProto(t *testing.T) {
	want := relayTS(t)
	if os.Getenv("UPDATE_RELAY_TS") == "1" {
		if err := os.WriteFile(relayTSPath, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(relayTSPath)
	if err != nil {
		t.Fatalf("%v; generate it with UPDATE_RELAY_TS=1 go test ./proto -run TestRelayTS", err)
	}
	if string(got) != want {
		t.Fatalf("%s is stale: regenerate it with UPDATE_RELAY_TS=1 go test ./proto -run TestRelayTS", relayTSPath)
	}
}

func TestRelayFramesListsEveryFrame(t *testing.T) {
	listed := map[string]bool{}
	for _, f := range RelayFrames {
		listed[f] = true
	}
	for _, c := range relayConsts(t) {
		if !c.frame {
			continue
		}
		value := strings.Trim(c.value, `"`)
		if !listed[value] {
			t.Errorf("%s (%s) is missing from RelayFrames", c.name, value)
		}
		delete(listed, value)
	}
	for extra := range listed {
		t.Errorf("RelayFrames lists %q, which is not a frame constant", extra)
	}
}

type relayConst struct {
	name, value, comment string
	frame                bool // a frame type (a string), not a code or limit
}

// relayConsts reads relay.go's constants, in order, with their comments. The
// first const block is the frame types; later blocks are codes and limits.
func relayConsts(t *testing.T) []relayConst {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "relay.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var out []relayConst
	block := 0
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		block++
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			comment := strings.TrimSpace(vs.Doc.Text() + " " + vs.Comment.Text())
			var value string
			switch v := vs.Values[0].(type) {
			case *ast.BasicLit:
				value = v.Value
			case *ast.BinaryExpr: // 16 << 20
				value = v.X.(*ast.BasicLit).Value + " " + v.Op.String() + " " + v.Y.(*ast.BasicLit).Value
			default:
				t.Fatalf("%s: unsupported constant form", vs.Names[0].Name)
			}
			out = append(out, relayConst{name: vs.Names[0].Name, value: value, comment: comment, frame: block == 1})
		}
	}
	return out
}

func relayTS(t *testing.T) string {
	var b strings.Builder
	b.WriteString("// Code generated from daemon-go/proto/relay.go by TestRelayTSMatchesProto. DO NOT EDIT.\n")
	b.WriteString("// Regenerate: cd daemon-go && UPDATE_RELAY_TS=1 go test ./proto -run TestRelayTS\n\n")
	var frames []string
	for _, c := range relayConsts(t) {
		if c.comment != "" {
			for _, line := range strings.Split(c.comment, "\n") {
				if line = strings.TrimSpace(line); line != "" {
					b.WriteString("// " + line + "\n")
				}
			}
		}
		b.WriteString("export const " + c.name + " = " + c.value + ";\n") // a Go string literal is a TS one
		if c.frame {
			frames = append(frames, "typeof "+c.name)
		}
	}
	b.WriteString("\nexport type RelayFrameType =\n\t| " + strings.Join(frames, "\n\t| ") + ";\n")
	return b.String()
}
