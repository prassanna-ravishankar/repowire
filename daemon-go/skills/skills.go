// Package skills holds the agent skills `repowire mcp` serves through the MCP
// Skills extension (io.modelcontextprotocol/skills, SEP-2640): each directory
// here is one skill, its SKILL.md at the root. The catalog is built once from
// the embedded files: every skill's frontmatter as written, and a complete
// resources manifest with each file's digest and size.
package skills

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

//go:embed cross-agent-plan cross-agent-review delegate repowire-patterns
var embedded embed.FS

// Extension is the capability key a server declares to serve skills.
const Extension = "io.modelcontextprotocol/skills"

// Resource is one file of a skill in its manifest.
type Resource struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"` // "sha256:" and 64 lowercase hex over the raw bytes
	Size   int    `json:"size"`
}

// Skill is one skills/list entry.
type Skill struct {
	URI         string         `json:"uri"` // its SKILL.md
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   []Resource     `json:"resources"`
}

// File is one servable skill file. Binary is a file that is not UTF-8
// text: it is served as a blob, so its bytes match its digest.
type File struct {
	URI, Name, Description, MIMEType string
	Data                             []byte
	Binary                           bool
}

// Catalog is every skill, sorted by URI, and each of their files by URI.
type Catalog struct {
	Skills []Skill
	Files  map[string]File
}

// Skill returns the skill whose SKILL.md is uri.
func (c *Catalog) Skill(uri string) (Skill, bool) {
	for _, s := range c.Skills {
		if s.URI == uri {
			return s, true
		}
	}
	return Skill{}, false
}

var load = sync.OnceValues(func() (*Catalog, error) { return build(embedded) })

// Load returns the embedded catalog, built on first use.
func Load() (*Catalog, error) { return load() }

func build(fsys fs.FS) (*Catalog, error) {
	roots, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	c := &Catalog{Files: map[string]File{}}
	for _, root := range roots {
		if !root.IsDir() {
			continue
		}
		name := root.Name()
		front, err := frontmatter(fsys, name)
		if err != nil {
			return nil, err
		}
		description, _ := front["description"].(string)
		skill := Skill{URI: uri(name, "SKILL.md"), Frontmatter: front}
		err = fs.WalkDir(fsys, name, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			rel := strings.TrimPrefix(p, name+"/")
			sum := sha256.Sum256(data)
			binary := !utf8.Valid(data)
			f := File{URI: uri(name, rel), Name: name + "/" + rel, MIMEType: mimeType(rel, binary), Data: data, Binary: binary}
			if rel == "SKILL.md" {
				f.Name, f.Description = name, description
			}
			c.Files[f.URI] = f
			skill.Resources = append(skill.Resources, Resource{URI: f.URI, Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: len(data)})
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Slice(skill.Resources, func(i, j int) bool { return skill.Resources[i].URI < skill.Resources[j].URI })
		c.Skills = append(c.Skills, skill)
	}
	sort.Slice(c.Skills, func(i, j int) bool { return c.Skills[i].URI < c.Skills[j].URI })
	return c, nil
}

// frontmatter reads a skill's SKILL.md frontmatter. Its name must be the
// skill's directory, and it must have a description.
func frontmatter(fsys fs.FS, name string) (map[string]any, error) {
	data, err := fs.ReadFile(fsys, name+"/SKILL.md")
	if err != nil {
		return nil, fmt.Errorf("skill %s: %w", name, err)
	}
	// Read with LF line ends, so a CRLF checkout parses too; the file's
	// bytes, digest and size stay as they are.
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	rest, ok := bytes.CutPrefix(data, []byte("---\n"))
	block, _, closed := bytes.Cut(rest, []byte("\n---\n"))
	if !ok || !closed {
		return nil, fmt.Errorf("skill %s: SKILL.md does not open with --- frontmatter ---", name)
	}
	front := map[string]any{}
	if err := yaml.Unmarshal(block, &front); err != nil {
		return nil, fmt.Errorf("skill %s: frontmatter: %w", name, err)
	}
	if front["name"] != name {
		return nil, fmt.Errorf("skill %s: frontmatter name %v is not its directory", name, front["name"])
	}
	if d, _ := front["description"].(string); d == "" {
		return nil, fmt.Errorf("skill %s: frontmatter has no description", name)
	}
	return front, nil
}

// uri is a skill file's URI, each path segment escaped.
func uri(skill, file string) string {
	parts := strings.Split(file, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "skill://" + skill + "/" + strings.Join(parts, "/")
}

func mimeType(file string, binary bool) string {
	if path.Ext(file) == ".md" && !binary {
		return "text/markdown"
	}
	if t := mime.TypeByExtension(path.Ext(file)); t != "" {
		return t
	}
	if binary {
		return "application/octet-stream"
	}
	return "text/plain"
}
