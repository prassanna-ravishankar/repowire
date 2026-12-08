package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/fsutil"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Runtime config belongs to the runtime. Setup registers its MCP servers
// through the runtime's own CLI (`claude mcp add`, `codex mcp add`), and edits
// hook files in place: only the events it changes are rewritten, the rest of
// the file keeps its keys, order and formatting, and the result replaces the
// file by atomic rename. Nothing is written when nothing changed.

// editJSONHooks applies edit to the "hooks" object of the JSON file at path
// and writes back the events it changed, which it returns.
func editJSONHooks(path string, edit func(hooks map[string]any)) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	// An empty file, or one holding only null, is an empty object.
	if trimmed := bytes.TrimSpace(raw); string(trimmed) == "null" {
		raw = nil
	}
	data := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("corrupted JSON at %s: %w", path, err)
		}
		if err := checkHooksShape(raw, data); err != nil {
			return nil, fmt.Errorf("%s: %w; fix it by hand, then re-run setup", path, err)
		}
	}
	// A copy: edit may rewrite the hook lists in place.
	prior := map[string]any{}
	if hooks, ok := data["hooks"].(map[string]any); ok {
		copied, _ := json.Marshal(hooks)
		_ = json.Unmarshal(copied, &prior)
	}
	hooks := mapChild(data, "hooks")
	edit(hooks)
	var changed []string
	for event := range union(prior, hooks) {
		if !jsonEqual(prior[event], hooks[event]) {
			changed = append(changed, event)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	sort.Strings(changed)
	if len(bytes.TrimSpace(raw)) == 0 {
		out, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			return nil, err
		}
		return changed, fsutil.WriteFileAtomic(path, append(out, '\n'), 0o600)
	}
	unit := indentUnit(raw)
	out, err := setTopLevel(raw, "hooks", hooksObject(raw, hooks, unit), unit)
	if err != nil {
		return nil, fmt.Errorf("edit %s: %w", path, err)
	}
	return changed, fsutil.WriteFileAtomic(path, out, 0o600)
}

// checkHooksShape refuses what setup cannot edit without guessing: a
// duplicate "hooks" key (JSON readers disagree on which copy counts, and the
// edit would land in one while the next run reads the other), a duplicate
// event (one of the two lists would be lost), or hooks that are not an object.
func checkHooksShape(raw []byte, data map[string]any) error {
	if dup := duplicateKeys(gjson.ParseBytes(raw)); slices.Contains(dup, "hooks") {
		return fmt.Errorf(`"hooks" appears more than once`)
	}
	if value, ok := data["hooks"]; ok && value != nil {
		if _, ok := value.(map[string]any); !ok {
			return fmt.Errorf(`"hooks" is not an object`)
		}
	}
	if dup := duplicateKeys(gjson.GetBytes(raw, "hooks")); len(dup) > 0 {
		return fmt.Errorf("hooks has more than one %s list", strings.Join(dup, ", "))
	}
	return nil
}

// duplicateKeys lists the keys an object holds more than once.
func duplicateKeys(object gjson.Result) []string {
	if !object.IsObject() {
		return nil
	}
	seen := map[string]int{}
	var dup []string
	object.ForEach(func(key, _ gjson.Result) bool {
		if seen[key.String()]++; seen[key.String()] == 2 {
			dup = append(dup, key.String())
		}
		return true
	})
	return dup
}

// hooksObject is the text of the edited hooks object, one level deep. Events
// keep their order, new ones follow, and every value or hook entry that did
// not change keeps its original bytes.
func hooksObject(raw []byte, hooks map[string]any, unit string) string {
	original := map[string]gjson.Result{}
	var order []string
	if existing := gjson.GetBytes(raw, "hooks"); existing.IsObject() {
		existing.ForEach(func(key, value gjson.Result) bool {
			order = append(order, key.String())
			original[key.String()] = value
			return true
		})
	}
	var added []string
	for event := range hooks {
		if _, ok := original[event]; !ok {
			added = append(added, event)
		}
	}
	sort.Strings(added)
	var parts []string
	for _, event := range append(order, added...) {
		value, ok := hooks[event]
		if !ok {
			continue
		}
		key, _ := json.Marshal(event)
		parts = append(parts, unit+unit+string(key)+": "+hookList(original[event], value, unit))
	}
	if len(parts) == 0 {
		return "{}"
	}
	return "{\n" + strings.Join(parts, ",\n") + "\n" + unit + "}"
}

// hookList is the text of one event's hook list, two levels deep, reusing the
// original bytes of each entry still in it.
func hookList(original gjson.Result, value any, unit string) string {
	if original.Exists() && jsonEqual(original.Value(), value) {
		return original.Raw
	}
	items, ok := value.([]any)
	if !ok {
		encoded, _ := json.MarshalIndent(value, unit+unit, unit)
		return string(encoded)
	}
	olds := original.Array()
	used := make([]bool, len(olds))
	inner := strings.Repeat(unit, 3)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		text := ""
		for i, old := range olds {
			if !used[i] && jsonEqual(old.Value(), item) {
				used[i], text = true, old.Raw
				break
			}
		}
		if text == "" {
			encoded, _ := json.MarshalIndent(item, inner, unit)
			text = string(encoded)
		}
		parts = append(parts, inner+text)
	}
	if len(parts) == 0 {
		return "[]"
	}
	return "[\n" + strings.Join(parts, ",\n") + "\n" + unit + unit + "]"
}

// setTopLevel sets the root object's key to the JSON text value: in place
// when the key exists, otherwise as a last member indented like the rest.
func setTopLevel(raw []byte, key, value, unit string) ([]byte, error) {
	if gjson.GetBytes(raw, sjsonKey(key)).Exists() {
		return sjson.SetRawBytes(raw, sjsonKey(key), []byte(value))
	}
	end := bytes.LastIndexByte(raw, '}')
	if end < 0 {
		return nil, fmt.Errorf("no root object")
	}
	head := bytes.TrimRight(raw[:end], " \t\r\n")
	separator := ","
	if bytes.HasSuffix(head, []byte("{")) {
		separator = ""
	}
	encodedKey, _ := json.Marshal(key)
	out := append([]byte{}, head...)
	out = append(out, separator+"\n"+unit+string(encodedKey)+": "+value+"\n"...)
	return append(out, raw[end:]...), nil
}

// setJSONValue sets key, an sjson path, to value in raw, or deletes it when
// !present, leaving every other byte as it was. The value is indented to
// match the file.
func setJSONValue(raw []byte, key string, value any, present bool) ([]byte, error) {
	if !present {
		return sjson.DeleteBytes(raw, key)
	}
	unit := indentUnit(raw)
	encoded, err := json.MarshalIndent(value, strings.Repeat(unit, strings.Count(key, ".")-strings.Count(key, "\\.")+1), unit)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(raw, key, encoded)
}

// deleteJSONKey removes key, an sjson path, from the JSON file at path in
// place, writing only when it was there.
func deleteJSONKey(path, key string) (bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !gjson.GetBytes(raw, key).Exists() {
		return false, nil
	}
	out, err := sjson.DeleteBytes(raw, key)
	if err != nil {
		return false, err
	}
	return true, fsutil.WriteFileAtomic(path, out, 0o600)
}

func union(a, b map[string]any) map[string]bool {
	keys := map[string]bool{}
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	return keys
}

// jsonEqual compares two decoded JSON values by their encoding, so a []any
// built by setup equals the same list read back from disk.
func jsonEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	var x, y any
	_ = json.Unmarshal(left, &x)
	_ = json.Unmarshal(right, &y)
	return reflect.DeepEqual(x, y)
}

// indentUnit is the indentation the file already uses, two spaces if none.
func indentUnit(raw []byte) string {
	for _, line := range strings.Split(string(raw), "\n") {
		if trimmed := strings.TrimLeft(line, " \t"); trimmed != "" && len(trimmed) < len(line) {
			return line[:len(line)-len(trimmed)]
		}
	}
	return "  "
}

// sjsonKey escapes a key for an sjson path.
func sjsonKey(key string) string {
	var b strings.Builder
	for _, r := range key {
		if !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ensureClaudeMCP registers spec in Claude Code's user scope through its CLI
// unless the same server is already there. It reads ~/.claude.json only to
// compare; Claude Code does the write. Claude refuses to add a name that
// exists, so a stale entry is removed first, and put back as it was if the
// add then fails: a failed setup never leaves the user without the server.
func ensureClaudeMCP(spec service.MCPServerSpec) (bool, error) {
	ctx := context.Background()
	previous := ""
	if current := claudeUserMCP(spec.Name); current != nil {
		if sameClaudeMCP(current, spec) {
			return false, nil
		}
		raw, _ := os.ReadFile(home(".claude.json"))
		previous = gjson.GetBytes(raw, "mcpServers."+sjsonKey(spec.Name)).Raw
		if err := service.RemoveClaudeMCP(ctx, "", "user", spec.Name); err != nil {
			return false, err
		}
	}
	spec.Scope = "user"
	err := service.AddClaudeMCP(ctx, "", spec)
	if err == nil {
		return true, nil
	}
	// An add that timed out may still have written its entry.
	if current := claudeUserMCP(spec.Name); current != nil && sameClaudeMCP(current, spec) {
		return true, nil
	}
	if previous == "" {
		return false, err
	}
	if restoreErr := restoreClaudeMCP(spec.Name, previous); restoreErr != nil {
		return false, fmt.Errorf("%w; putting the previous %s entry back also failed: %v", err, spec.Name, restoreErr)
	}
	return false, fmt.Errorf("%w; the previous %s entry is back in place", err, spec.Name)
}

// restoreClaudeMCP puts a removed user-scope entry back: through Claude's CLI,
// or, if that fails too, by an in-place edit of ~/.claude.json.
// It reports success only once the entry reads back as the saved one.
func restoreClaudeMCP(name, entry string) error {
	var saved any
	if err := json.Unmarshal([]byte(entry), &saved); err != nil {
		return err
	}
	restored := func() bool {
		current := claudeUserMCP(name)
		return current != nil && jsonEqual(current, saved)
	}
	if restored() {
		return nil
	}
	if claudeUserMCP(name) == nil && service.AddClaudeMCPJSON(context.Background(), "user", name, entry) == nil && restored() {
		return nil
	}
	path := home(".claude.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := sjson.SetRawBytes(raw, "mcpServers."+sjsonKey(name), []byte(entry))
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(path, out, 0o600); err != nil {
		return err
	}
	if !restored() {
		return fmt.Errorf("the entry does not read back as it was")
	}
	return nil
}

// removeClaudeMCP takes name out of Claude Code's user scope: through its CLI,
// or, with Claude Code gone, by an in-place edit nothing else is racing.
func removeClaudeMCP(name string) (bool, error) {
	if claudeUserMCP(name) == nil {
		return false, nil
	}
	if _, err := exec.LookPath("claude"); err == nil {
		return true, service.RemoveClaudeMCP(context.Background(), "", "user", name)
	}
	return deleteJSONKey(home(".claude.json"), "mcpServers."+sjsonKey(name))
}

func claudeUserMCP(name string) map[string]any {
	root, _ := readJSON(home(".claude.json"), false)
	servers, _ := root["mcpServers"].(map[string]any)
	server, _ := servers[name].(map[string]any)
	return server
}

func sameClaudeMCP(current map[string]any, spec service.MCPServerSpec) bool {
	kind, _ := current["type"].(string)
	if kind == "" {
		kind = "stdio"
	}
	want := map[string]any{"type": spec.Type, "command": deref(spec.Command), "args": spec.Args, "env": spec.Env}
	got := map[string]any{"type": kind, "command": current["command"], "args": current["args"], "env": current["env"]}
	if len(spec.Args) == 0 && current["args"] == nil {
		got["args"] = spec.Args
	}
	if len(spec.Env) == 0 && current["env"] == nil {
		got["env"] = spec.Env
	}
	return jsonEqual(want, got)
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// codexMCPServer is what `codex mcp get --json` reports of a stdio server.
type codexMCPServer struct {
	Transport struct {
		Type    string            `json:"type"`
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	} `json:"transport"`
}

// ensureCodexMCP registers Repowire's stdio server with Codex through its CLI
// unless the same one is already there. `codex mcp add` replaces the whole
// server entry, its tools.* approvals included, so the caller re-applies those.
func ensureCodexMCP(command string, args []string, env map[string]string) (bool, error) {
	out, err := codexCommand(false, "mcp", "get", "repowire", "--json")
	if err == nil {
		var current codexMCPServer
		if json.Unmarshal(out, &current) == nil && current.Transport.Type == "stdio" && current.Transport.Command == command &&
			reflect.DeepEqual(current.Transport.Args, args) && reflect.DeepEqual(current.Transport.Env, env) {
			return false, nil
		}
	}
	add := []string{"mcp", "add", "repowire"}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		add = append(add, "--env", key+"="+env[key])
	}
	add = append(append(add, "--", command), args...)
	if out, err := codexCommand(true, add...); err != nil {
		shown, secrets := service.RedactArgv(add)
		return false, fmt.Errorf("codex %s: %w: %s", shown, err, service.RedactText(strings.TrimSpace(string(out)), secrets))
	}
	return true, nil
}

// codexCommand runs codex; combined says whether stderr joins the output.
func codexCommand(combined bool, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	path, err := execLookPath("codex")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	if combined {
		return cmd.CombinedOutput()
	}
	return cmd.Output()
}
