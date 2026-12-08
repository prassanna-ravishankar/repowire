package cli

import (
	"fmt"
	"reflect"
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

// tomlChange is one change setup means to make: kv set in table, or, with
// remove, table and everything under it dropped.
type tomlChange struct {
	table  []string
	kv     []tomlKV
	remove bool
}

// checkedTomlEdit allows writing edited over original only if both parse and
// edited means exactly original with changes applied. The line editor can be
// fooled (a """ string holding a line like [x], our table written inline);
// this check is what keeps a mistake from reaching Codex, valid or not.
func checkedTomlEdit(path, original, edited string, changes []tomlChange) error {
	var before, after, want map[string]any
	if _, err := toml.Decode(original, &before); err != nil {
		return fmt.Errorf("%s does not parse (%v); fix it, then re-run setup", path, err)
	}
	_, _ = toml.Decode(original, &want)
	if _, err := toml.Decode(edited, &after); err == nil && applyTomlChanges(want, changes) == nil && reflect.DeepEqual(pruneEmptyTables(after), pruneEmptyTables(want)) {
		return nil
	}
	for _, change := range changes {
		if change.remove || !tomlDefined(before, change.table) {
			continue
		}
		if !tomlHasSection(original, change.table) {
			header := tomlTableHeader(change.table)
			return fmt.Errorf("%s defines %s other than as a %s section (an inline table or dotted keys); rewrite it as a %s section, then re-run setup; the file is unchanged", path, strings.Trim(header, "[]"), header, header)
		}
	}
	return fmt.Errorf("setup's edit of %s would change more than its own keys; the file is unchanged", path)
}

// applyTomlChanges applies changes to a decoded document.
func applyTomlChanges(doc map[string]any, changes []tomlChange) error {
	for _, change := range changes {
		parent := doc
		path := change.table
		if change.remove {
			path = path[:len(path)-1]
		}
		for _, key := range path {
			next, ok := parent[key]
			if !ok {
				if change.remove {
					parent = nil
					break
				}
				next = map[string]any{}
				parent[key] = next
			}
			table, ok := next.(map[string]any)
			if !ok {
				return fmt.Errorf("%s is not a table", key)
			}
			parent = table
		}
		if change.remove {
			if parent != nil {
				delete(parent, change.table[len(change.table)-1])
			}
			continue
		}
		for _, pair := range change.kv {
			var value map[string]any
			if _, err := toml.Decode("v = "+pair.value, &value); err != nil {
				return err
			}
			parent[pair.key] = value["v"]
		}
	}
	return nil
}

// pruneEmptyTables drops tables left empty (a parent whose only child setup
// removed), which mean nothing to Codex.
func pruneEmptyTables(doc map[string]any) map[string]any {
	for key, value := range doc {
		if table, ok := value.(map[string]any); ok {
			if len(pruneEmptyTables(table)) == 0 {
				delete(doc, key)
			}
		}
	}
	return doc
}

func tomlDefined(doc map[string]any, path []string) bool {
	var node any = doc
	for _, key := range path {
		table, ok := node.(map[string]any)
		if !ok {
			return false
		}
		if node, ok = table[key]; !ok {
			return false
		}
	}
	return true
}

func tomlHasSection(content string, table []string) bool {
	for _, line := range strings.Split(content, "\n") {
		if path, array, ok := tomlHeader(line); ok && !array && slices.Equal(path, table) {
			return true
		}
	}
	return false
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
