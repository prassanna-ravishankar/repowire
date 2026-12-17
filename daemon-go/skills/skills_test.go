package skills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

// The embedded catalog is the four skills, each named for its directory, and
// its manifest is every file with the digest and size of its bytes.
func TestTheEmbeddedCatalogDescribesItsFiles(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range c.Skills {
		name, _ := s.Frontmatter["name"].(string)
		names = append(names, name)
		if s.URI != "skill://"+name+"/SKILL.md" {
			t.Errorf("%s: uri %q", name, s.URI)
		}
		if d, _ := s.Frontmatter["description"].(string); d == "" {
			t.Errorf("%s: no description", name)
		}
		var files []string
		_ = fs.WalkDir(embedded, name, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, p)
			}
			return err
		})
		if len(s.Resources) != len(files) || !containsURI(s.Resources, s.URI) {
			t.Errorf("%s: manifest %+v, files %v", name, s.Resources, files)
		}
		for _, r := range s.Resources {
			data, err := fs.ReadFile(embedded, strings.TrimPrefix(r.URI, "skill://"))
			if err != nil {
				t.Fatalf("%s: %v", r.URI, err)
			}
			sum := sha256.Sum256(data)
			if r.Digest != "sha256:"+hex.EncodeToString(sum[:]) || r.Size != len(data) {
				t.Errorf("%s: digest %s size %d, want the bytes'", r.URI, r.Digest, r.Size)
			}
			if f := c.Files[r.URI]; string(f.Data) != string(data) {
				t.Errorf("%s: served file differs from its bytes", r.URI)
			}
		}
		if f := c.Files[s.URI]; f.MIMEType != "text/markdown" || f.Name != name || f.Description == "" {
			t.Errorf("%s: SKILL.md served as %+v", name, f)
		}
	}
	if got := strings.Join(names, ","); got != "cross-agent-plan,cross-agent-review,delegate,repowire-patterns" {
		t.Fatalf("skills = %s", got)
	}
	if _, ok := c.Skill("skill://delegate/SKILL.md"); !ok {
		t.Fatal("skill by uri: delegate not found")
	}
	if _, ok := c.Skill("skill://delegate/other.md"); ok {
		t.Fatal("skill by uri: a non-SKILL.md uri found a skill")
	}
}

func containsURI(rs []Resource, uri string) bool {
	for _, r := range rs {
		if r.URI == uri {
			return true
		}
	}
	return false
}

// A skill the extension would reject is refused when the catalog is built.
func TestACatalogRefusesASkillTheExtensionWouldReject(t *testing.T) {
	for name, md := range map[string]string{
		"no frontmatter":       "# x\n",
		"unclosed frontmatter": "---\nname: x\ndescription: d\n",
		"another name":         "---\nname: y\ndescription: d\n---\nbody\n",
		"no description":       "---\nname: x\n---\nbody\n",
	} {
		if _, err := build(fstest.MapFS{"x/SKILL.md": {Data: []byte(md)}}); err == nil {
			t.Errorf("%s: built", name)
		}
	}
	c, err := build(fstest.MapFS{
		"x/SKILL.md":         {Data: []byte("---\nname: x\ndescription: d\nlicense: MIT\n---\nbody\n")},
		"x/references/a.txt": {Data: []byte("a")},
		"x/img/blob":         {Data: []byte{0xff, 0xfe, 0x00}},
		"x/notes #1.md":      {Data: []byte("n")},
		"crlf/SKILL.md":      {Data: []byte("---\r\nname: crlf\r\ndescription: d\r\n---\r\nbody\r\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := c.Skill("skill://x/SKILL.md")
	if !ok {
		t.Fatalf("skill x missing: %+v", c.Skills)
	}
	// A CRLF SKILL.md parses, and is served as its own bytes.
	crlf, ok := c.Skill("skill://crlf/SKILL.md")
	if !ok || crlf.Frontmatter["name"] != "crlf" || !bytes.Contains(c.Files["skill://crlf/SKILL.md"].Data, []byte("\r\n")) {
		t.Fatalf("a CRLF skill = %+v", crlf)
	}
	if f, ok := c.Files["skill://x/notes%20%231.md"]; !ok || f.Name != "x/notes #1.md" {
		t.Fatalf("a file name that needs escaping: %v", c.Files)
	}
	bin := c.Files["skill://x/img/blob"]
	if !bin.Binary || bin.MIMEType != "application/octet-stream" || c.Files["skill://x/SKILL.md"].Binary {
		t.Fatalf("binary file = %+v", bin)
	}
	if s.Frontmatter["license"] != "MIT" || len(s.Resources) != 4 || s.Resources[3].URI != "skill://x/references/a.txt" || c.Files["skill://x/references/a.txt"].MIMEType != "text/plain; charset=utf-8" {
		t.Fatalf("a skill with a nested file = %+v %+v", s, c.Files)
	}
}
