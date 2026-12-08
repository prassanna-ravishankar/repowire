package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Setup's edits to ~/.codex/config.toml are line edits, so comments, order
// and everything setup does not own stay as they are. Tables and keys are
// matched by meaning, not spelling: `[ a."b" ] # note` is table a.b. Every
// result is checked with a TOML parser before it is written; an edit that
// would not parse is refused and the file left alone.

// tomlKV is one key setup sets in a table.
type tomlKV struct{ key, value string }

// parseTomlKey reads a dotted key (bare, "basic" or 'literal' parts) from the
// start of s and returns its parts and what follows it.
func parseTomlKey(s string) ([]string, string, bool) {
	var keys []string
	for {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return nil, "", false
		}
		switch s[0] {
		case '"':
			end := 1
			for end < len(s) && s[end] != '"' {
				if s[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(s) {
				return nil, "", false
			}
			key, err := strconv.Unquote(s[:end+1])
			if err != nil {
				return nil, "", false
			}
			keys, s = append(keys, key), s[end+1:]
		case '\'':
			end := strings.IndexByte(s[1:], '\'')
			if end < 0 {
				return nil, "", false
			}
			keys, s = append(keys, s[1:1+end]), s[2+end:]
		default:
			end := 0
			for end < len(s) && tomlBare(s[end]) {
				end++
			}
			if end == 0 {
				return nil, "", false
			}
			keys, s = append(keys, s[:end]), s[end:]
		}
		s = strings.TrimLeft(s, " \t")
		if !strings.HasPrefix(s, ".") {
			return keys, s, true
		}
		s = s[1:]
	}
}

func tomlBare(c byte) bool {
	return c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// tomlHeader parses a table header line, [a.b] or [[a.b]], allowing spaces,
// quoted parts and a trailing comment.
func tomlHeader(line string) (path []string, array, ok bool) {
	text := strings.TrimSpace(line)
	if !strings.HasPrefix(text, "[") {
		return nil, false, false
	}
	array = strings.HasPrefix(text, "[[")
	closing := "]"
	body := text[1:]
	if array {
		closing, body = "]]", text[2:]
	}
	keys, rest, ok := parseTomlKey(body)
	if !ok || !strings.HasPrefix(rest, closing) {
		return nil, false, false
	}
	if rest = strings.TrimSpace(rest[len(closing):]); rest != "" && !strings.HasPrefix(rest, "#") {
		return nil, false, false
	}
	return keys, array, true
}

// tomlKeyLine parses a `key = value` line's key.
func tomlKeyLine(line string) ([]string, bool) {
	keys, rest, ok := parseTomlKey(line)
	return keys, ok && strings.HasPrefix(rest, "=")
}

// tomlKeyText renders one key part, quoted only when it must be.
func tomlKeyText(key string) string {
	bare := key != ""
	for i := 0; i < len(key); i++ {
		bare = bare && tomlBare(key[i])
	}
	if bare {
		return key
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range key {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func tomlTableHeader(table []string) string {
	parts := make([]string, len(table))
	for i, key := range table {
		parts[i] = tomlKeyText(key)
	}
	return "[" + strings.Join(parts, ".") + "]"
}

// setTomlKeys sets each key of kv in table: on its own line where the key
// already is, after the table's last key otherwise, or in a new table at the
// end. Comments and other keys in the table stay.
func setTomlKeys(content string, table []string, kv []tomlKV) string {
	lines := strings.Split(content, "\n")
	start := -1
	for i, line := range lines {
		if path, array, ok := tomlHeader(line); ok && !array && slices.Equal(path, table) {
			start = i
			break
		}
	}
	if start < 0 {
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, tomlTableHeader(table))
		for _, pair := range kv {
			lines = append(lines, tomlKeyText(pair.key)+" = "+pair.value)
		}
		return strings.Join(lines, "\n") + "\n"
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if _, _, ok := tomlHeader(lines[i]); ok {
			end = i
			break
		}
	}
	set := map[string]bool{}
	last := start
	for i := start + 1; i < end; i++ {
		keys, ok := tomlKeyLine(lines[i])
		if !ok {
			continue
		}
		last = i
		for _, pair := range kv {
			if len(keys) == 1 && keys[0] == pair.key && !set[pair.key] {
				lines[i] = tomlKeyText(pair.key) + " = " + pair.value
				set[pair.key] = true
			}
		}
	}
	var added []string
	for _, pair := range kv {
		if !set[pair.key] {
			added = append(added, tomlKeyText(pair.key)+" = "+pair.value)
		}
	}
	if len(added) == 0 {
		return strings.Join(lines, "\n")
	}
	lines = append(lines[:last+1], append(added, lines[last+1:]...)...)
	return strings.Join(lines, "\n")
}

// removeTomlTables drops every table at or under prefix, with its body.
func removeTomlTables(content string, prefix []string) string {
	var out []string
	inside := false
	for _, line := range strings.Split(content, "\n") {
		if path, _, ok := tomlHeader(line); ok {
			inside = len(path) >= len(prefix) && slices.Equal(path[:len(prefix)], prefix)
		}
		if !inside {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// tomlParses reports whether content is valid TOML.
func tomlParses(content string) error {
	var doc map[string]any
	_, err := toml.Decode(content, &doc)
	return err
}

// checkedTomlEdit returns edited if it parses. An edit of a file that parsed
// into one that does not is refused, so a mistake never reaches Codex.
func checkedTomlEdit(path, original, edited string) error {
	if err := tomlParses(original); err != nil {
		return fmt.Errorf("%s does not parse (%v); fix it, then re-run setup", path, err)
	}
	if err := tomlParses(edited); err != nil {
		return fmt.Errorf("setup's edit of %s would not parse (%v); the file is unchanged", path, err)
	}
	return nil
}

// codexFeatureSetting reads features.<name> from ~/.codex/config.toml in any
// form TOML allows ([features], a dotted key, an inline table) and reports
// whether it is set and to what.
func codexFeatureSetting(name string) (value, set bool) {
	var doc map[string]any
	if _, err := toml.DecodeFile(home(".codex", "config.toml"), &doc); err != nil {
		return false, false
	}
	features, _ := doc["features"].(map[string]any)
	value, set = features[name].(bool)
	return value, set
}
