package cli

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/hooks"
	"gopkg.in/yaml.v3"
)

func runAgents(argv []string) int {
	if len(argv) == 0 || argv[0] != "create" {
		return usage("advanced agents create NAME [--path PATH] [--backend BACKEND] [--force]")
	}
	a := parse(argv[1:], "force", "json")
	if len(a.pos) < 1 {
		return usage("advanced agents create NAME")
	}
	name := a.pos[0]
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(name) {
		return fatal(fmt.Errorf("invalid agent name %q", name))
	}
	path := a.string("path", "")
	if path == "" {
		root := gitRoot()
		path = filepath.Join(root, ".repowire", "agents", name)
	}
	path = abs(path)
	if _, err := os.Stat(path); err == nil && !a.bool("force") {
		return fatal(fmt.Errorf("%s already exists (pass --force)", path))
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fatal(err)
	}
	agents := fmt.Sprintf("# %s\n\nYou are a durable Repowire worker. Read the assigned job, acknowledge receipt, do the work, and update the job with the current attempt id.\n", name)
	if err := os.WriteFile(filepath.Join(path, "AGENTS.md"), []byte(agents), 0o644); err != nil {
		return fatal(err)
	}
	_ = os.Remove(filepath.Join(path, "CLAUDE.md"))
	if err := os.Symlink("AGENTS.md", filepath.Join(path, "CLAUDE.md")); err != nil {
		_ = os.WriteFile(filepath.Join(path, "CLAUDE.md"), []byte(agents), 0o644)
	}
	backend := a.string("backend", "codex")
	readme := fmt.Sprintf("# %s\n\nCreate a job:\n\n```sh\nrepowire advanced jobs create \"Task\" --path %q --backend %s\n```\n", name, path, backend)
	_ = os.WriteFile(filepath.Join(path, "README.md"), []byte(readme), 0o644)
	if a.bool("json") {
		printJSON(map[string]any{"name": name, "path": path, "backend": backend})
	} else {
		fmt.Println(path)
	}
	return 0
}

func gitRoot() string {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err == nil {
		return strings.TrimSpace(string(out))
	}
	return mustGetwd()
}

func runMemory(argv []string) int {
	if len(argv) == 0 {
		return usage("advanced memory <path|list|show|search|write>")
	}
	a := parse(argv[1:], "all", "append", "force")
	dir, err := memoryDir(a)
	if err != nil {
		return fatal(err)
	}
	switch argv[0] {
	case "path":
		fmt.Println(dir)
		return 0
	case "list":
		entries, _ := filepath.Glob(filepath.Join(dir, "*.md"))
		sort.Strings(entries)
		for _, path := range entries {
			if filepath.Base(path) != "MEMORY.md" {
				fmt.Println(strings.TrimSuffix(filepath.Base(path), ".md"))
			}
		}
		return 0
	case "show":
		if len(a.pos) < 1 {
			return usage("advanced memory show SLUG")
		}
		raw, err := os.ReadFile(filepath.Join(dir, a.pos[0]+".md"))
		if err != nil {
			return fatal(err)
		}
		fmt.Print(string(raw))
		return 0
	case "search":
		if len(a.pos) < 1 {
			return usage("advanced memory search QUERY")
		}
		query := strings.ToLower(strings.Join(a.pos, " "))
		roots := []string{dir}
		if a.bool("all") {
			roots = []string{home(".repowire", "memory"), home(".repowire", "orchestrator", "memory")}
		}
		for _, root := range roots {
			_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(path, ".md") {
					raw, _ := os.ReadFile(path)
					for index, line := range strings.Split(string(raw), "\n") {
						if strings.Contains(strings.ToLower(line), query) {
							fmt.Printf("%s:%d %s\n", path, index+1, strings.TrimSpace(line))
							break
						}
					}
				}
				return nil
			})
		}
		return 0
	case "write":
		if len(a.pos) < 1 {
			return usage("advanced memory write SLUG --body BODY")
		}
		slug := a.pos[0]
		if !safeMemoryName(slug) {
			return fatal(fmt.Errorf("slug must match ^[a-zA-Z0-9._-]+$"))
		}
		body := a.string("body", "")
		if body == "" {
			return fatal(fmt.Errorf("--body is required"))
		}
		if a.bool("append") && a.bool("force") {
			return fatal(fmt.Errorf("--append and --force are mutually exclusive"))
		}
		_ = os.MkdirAll(dir, 0o700)
		path := filepath.Join(dir, slug+".md")
		if existing, err := os.ReadFile(path); err == nil {
			if a.bool("append") {
				body = strings.TrimSpace(memoryBody(string(existing))) + "\n\n" + strings.TrimSpace(body)
			} else if !a.bool("force") {
				return fatal(fmt.Errorf("%s exists (pass --append or --force)", path))
			}
		}
		description := a.string("description", "")
		kind := a.string("type", "reference")
		if !safeMemoryName(kind) {
			return fatal(fmt.Errorf("type must match ^[a-zA-Z0-9._-]+$"))
		}
		body = strings.TrimSpace(body)
		if !strings.HasPrefix(body, "# ") {
			title := strings.Title(strings.ReplaceAll(strings.ReplaceAll(slug, "-", " "), "_", " ")) //nolint:staticcheck
			body = "# " + title + "\n\n" + body
		}
		content := fmt.Sprintf("---\nname: %s\ndescription: %s\nmetadata:\n  type: %s\n  updated_at: %s\n---\n\n%s\n", strconv.Quote(slug), strconv.Quote(description), strconv.Quote(kind), strconv.Quote(time.Now().UTC().Format(time.RFC3339)), body)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return fatal(err)
		}
		refreshMemoryIndex(dir)
		fmt.Println(path)
		return 0
	default:
		return usage("advanced memory <path|list|show|search|write>")
	}
}

func memoryDir(a args) (string, error) {
	scope := a.string("scope", "")
	if scope == "" {
		scope = "user"
		if withinPath(mustGetwd(), home(".repowire", "orchestrator")) {
			scope = "orchestrator"
		}
	}
	root := home(".repowire", "memory")
	switch scope {
	case "global", "user":
		return filepath.Join(root, scope), nil
	case "project", "projects":
		name := first(a.string("project", ""), filepath.Base(mustGetwd()))
		if !safeMemoryName(name) {
			return "", fmt.Errorf("project must match ^[a-zA-Z0-9._-]+$")
		}
		return filepath.Join(root, "projects", name), nil
	case "persona", "personas":
		name := a.string("persona", "")
		if name == "" {
			raw, _ := os.ReadFile(home(".repowire", "orchestrator", "personas", "ACTIVE_PERSONA"))
			name = strings.TrimSpace(string(raw))
		}
		if name == "" {
			return "", fmt.Errorf("persona scope requires --persona or an active persona")
		}
		if !safeMemoryName(name) {
			return "", fmt.Errorf("persona must match ^[a-zA-Z0-9._-]+$")
		}
		return filepath.Join(root, "personas", name), nil
	case "orchestrator":
		target := home(".repowire", "orchestrator", "memory")
		link := filepath.Join(root, "orchestrator")
		_ = os.MkdirAll(root, 0o700)
		if _, err := os.Lstat(link); os.IsNotExist(err) {
			_ = os.Symlink(target, link)
		}
		return target, nil
	default:
		return "", fmt.Errorf("scope must be one of: global, user, project, projects, persona, personas, orchestrator")
	}
}

func safeMemoryName(value string) bool {
	return regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(strings.TrimSpace(value))
}

func withinPath(path, parent string) bool {
	path, _ = filepath.Abs(path)
	parent, _ = filepath.Abs(parent)
	rel, err := filepath.Rel(parent, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func memoryBody(content string) string {
	if !strings.HasPrefix(content, "---\n") {
		return content
	}
	if index := strings.Index(content[4:], "\n---\n"); index >= 0 {
		return content[4+index+5:]
	}
	return content
}
func refreshMemoryIndex(dir string) {
	entries, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	sort.Strings(entries)
	lines := []string{"# Memory", ""}
	for _, path := range entries {
		base := filepath.Base(path)
		if base != "MEMORY.md" {
			lines = append(lines, "- ["+strings.TrimSuffix(base, ".md")+"]("+base+")")
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func runOrchestrator(argv []string) int {
	if len(argv) == 0 {
		return usage("orchestrator <init|diff|update|start|persona>")
	}
	if argv[0] == "persona" {
		return runPersona(argv[1:])
	}
	a := parse(argv[1:], "force", "service")
	switch argv[0] {
	case "init":
		message, err := initOrchestrator(a.bool("force"))
		if err != nil {
			return fatal(err)
		}
		fmt.Println(message)
		return 0
	case "diff":
		return diffOrchestrator()
	case "update":
		return updateOrchestrator()
	case "start":
		workspace := home(".repowire", "orchestrator")
		if _, err := os.Stat(filepath.Join(workspace, "AGENTS.md")); os.IsNotExist(err) {
			if _, err := initOrchestrator(false); err != nil {
				return fatal(err)
			}
		}
		settings := map[string]any{}
		if raw, err := os.ReadFile(filepath.Join(workspace, "orchestrator.yaml")); err == nil {
			_ = yaml.Unmarshal(raw, &settings)
		}
		backend := first(a.string("runtime", ""), stringAny(settings["runtime"]), orchestratorRuntime())
		if backend == "" {
			return fatal(fmt.Errorf("no supported orchestrator runtime found"))
		}
		if a.bool("service") {
			fmt.Fprintln(os.Stderr, "warning: --service is planned; spawning in tmux")
		}
		c, err := newClient()
		if err != nil {
			return fatal(err)
		}
		currentCircle := ownCircle()
		circle := first(a.string("circle", ""), stringAny(settings["circle"]), currentCircle)
		if circle == "" {
			return fatal(fmt.Errorf("orchestrator start requires a circle in orchestrator.yaml or --circle"))
		}
		body := map[string]any{"path": workspace, "backend": backend, "circle": circle, "role": "orchestrator"}
		if pane := hooks.OwnPane().ID; pane != "" && circle == currentCircle {
			body["source_pane"] = pane
		}
		if profile := first(a.string("profile", ""), stringAny(settings["profile"])); profile != "" {
			body["profile"] = profile
		}
		if command := stringAny(settings["command"]); command != "" {
			delete(body, "backend")
			body["command"] = command
		}
		result, err := c.request("POST", "/spawn", body)
		if err != nil {
			return fatal(err)
		}
		printJSON(result)
		return 0
	default:
		return usage("orchestrator <init|diff|update|start|persona>")
	}
}

func initOrchestrator(force bool) (string, error) {
	workspace := home(".repowire", "orchestrator")
	marker := filepath.Join(workspace, "AGENTS.md")
	if _, err := os.Stat(marker); err == nil && !force {
		return "orchestrator already installed at " + workspace, nil
	}
	if _, err := os.Stat(marker); err == nil && force {
		backup := workspace + ".bak." + time.Now().UTC().Format("20060102T150405Z")
		if err := os.Rename(workspace, backup); err != nil {
			return "", fmt.Errorf("back up orchestrator workspace: %w", err)
		}
	}
	root := orchestratorAssetRoot
	if err := fs.WalkDir(orchestratorAssets, root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(root, path)
		target := filepath.Join(workspace, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		raw, err := orchestratorAssets.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o600)
	}); err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Join(workspace, "CLAUDE.md"))
	if err := os.Symlink("AGENTS.md", filepath.Join(workspace, "CLAUDE.md")); err != nil {
		return "", err
	}
	if err := linkOrchestratorSkills(workspace); err != nil {
		return "", err
	}
	return "orchestrator workspace created at " + workspace, nil
}

// linkOrchestratorSkills points .claude/skills/NAME at .agents/skills/NAME
// for every shipped skill, so Claude Code finds the skills Codex and Pi read.
func linkOrchestratorSkills(workspace string) error {
	for _, name := range orchestratorSkillNames() {
		link := filepath.Join(workspace, ".claude", "skills", name)
		_ = os.MkdirAll(filepath.Dir(link), 0o700)
		_ = os.RemoveAll(link)
		if err := os.Symlink(filepath.Join("..", "..", ".agents", "skills", name), link); err != nil {
			return err
		}
	}
	return nil
}

// The orchestrator workspace mixes files this release owns with files the
// user does. The templates are AGENTS.md, orchestrator.yaml.example and
// everything under .agents/: update rewrites them. SOUL.md, comms.md,
// projects.md, memory/, orchestrator.yaml and BOOTSTRAP.md are the user's
// once init has seeded them, and nothing after init touches them.
const orchestratorAssetRoot = "assets/orchestrator"

// orchestratorTemplates lists the shipped template files, relative to the
// workspace, in a stable order.
func orchestratorTemplates() []string {
	paths := []string{"AGENTS.md", "orchestrator.yaml.example"}
	_ = fs.WalkDir(orchestratorAssets, orchestratorAssetRoot+"/.agents", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			paths = append(paths, strings.TrimPrefix(path, orchestratorAssetRoot+"/"))
		}
		return nil
	})
	return paths
}

// templateDrift is each template whose workspace copy is missing or differs
// from the shipped one, with its status.
type templateDrift struct{ rel, status string }

func orchestratorDrift(workspace string) []templateDrift {
	var drift []templateDrift
	for _, rel := range orchestratorTemplates() {
		shipped, err := orchestratorAssets.ReadFile(orchestratorAssetRoot + "/" + rel)
		if err != nil {
			continue
		}
		local, err := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(rel)))
		switch {
		case err != nil:
			drift = append(drift, templateDrift{rel, "missing"})
		case !bytes.Equal(local, shipped):
			drift = append(drift, templateDrift{rel, "differs"})
		}
	}
	return drift
}

func orchestratorWorkspace() (string, error) {
	workspace := home(".repowire", "orchestrator")
	if _, err := os.Stat(filepath.Join(workspace, "AGENTS.md")); err != nil {
		return "", fmt.Errorf("workspace not initialized; run repowire orchestrator init")
	}
	return workspace, nil
}

func diffOrchestrator() int {
	workspace, err := orchestratorWorkspace()
	if err != nil {
		return fatal(err)
	}
	drift := orchestratorDrift(workspace)
	for _, d := range drift {
		fmt.Printf("%s: %s\n", d.rel, d.status)
	}
	if len(drift) == 0 {
		fmt.Println("orchestrator workspace is up to date")
	} else {
		fmt.Println("run `repowire orchestrator update` to take this release's templates")
	}
	return 0
}

// updateOrchestrator rewrites the templates that drifted. A copy that
// differs is first kept as FILE.bak.TIMESTAMP next to it; the user's own
// files are never read or written.
func updateOrchestrator() int {
	workspace, err := orchestratorWorkspace()
	if err != nil {
		return fatal(err)
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	drift := orchestratorDrift(workspace)
	for _, d := range drift {
		target := filepath.Join(workspace, filepath.FromSlash(d.rel))
		shipped, _ := orchestratorAssets.ReadFile(orchestratorAssetRoot + "/" + d.rel)
		note := "added"
		if d.status == "differs" {
			backup := target + ".bak." + stamp
			if err := os.Rename(target, backup); err != nil {
				return fatal(fmt.Errorf("keep %s: %w", d.rel, err))
			}
			note = "updated (yours kept as " + filepath.Base(backup) + ")"
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fatal(err)
		}
		if err := os.WriteFile(target, shipped, 0o600); err != nil {
			return fatal(fmt.Errorf("write %s: %w", d.rel, err))
		}
		fmt.Printf("%s: %s\n", d.rel, note)
	}
	if err := linkOrchestratorSkills(workspace); err != nil {
		return fatal(err)
	}
	if len(drift) == 0 {
		fmt.Println("orchestrator workspace is up to date")
		return 0
	}
	fmt.Println("A running orchestrator reads these at session start: restart it to load them (`repowire peers restart NAME`; it resumes with its context).")
	return 0
}

// orchestratorDriftHint is the one line setup prints when the workspace's
// templates differ from this release's, or "" when they match or there is
// no workspace.
func orchestratorDriftHint() string {
	workspace, err := orchestratorWorkspace()
	if err != nil {
		return ""
	}
	if n := len(orchestratorDrift(workspace)); n > 0 {
		return fmt.Sprintf("orchestrator: %d template file(s) differ from this release; see `repowire orchestrator diff`, then run `repowire orchestrator update`", n)
	}
	return ""
}

// orchestratorSkillNames are the shipped skills, read from the embedded tree.
func orchestratorSkillNames() []string {
	entries, _ := fs.ReadDir(orchestratorAssets, orchestratorAssetRoot+"/.agents/skills")
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names
}

func orchestratorRuntime() string {
	if runtimeAvailable("pi") && runtimeIntegrated("pi") {
		return "pi"
	}
	for _, name := range []string{"claude-code", "codex", "opencode"} {
		if runtimeAvailable(name) {
			return name
		}
	}
	return ""
}

func stringAny(value any) string {
	text, _ := value.(string)
	return text
}

func runPersona(argv []string) int {
	if len(argv) == 0 {
		return usage("orchestrator persona <list|show|path|use|clear>")
	}
	root := home(".repowire", "orchestrator")
	personas := filepath.Join(root, "personas")
	globalPersonas := home(".repowire", "personas")
	active := filepath.Join(personas, "ACTIVE_PERSONA")
	switch argv[0] {
	case "list":
		activeName := strings.TrimSpace(readText(active))
		for _, directory := range []string{personas, globalPersonas} {
			entries, _ := os.ReadDir(directory)
			for _, entry := range entries {
				if entry.IsDir() && safeMemoryName(entry.Name()) {
					marker := " "
					if entry.Name() == activeName {
						marker = "*"
					}
					fmt.Printf("%s %s (%s)\n", marker, entry.Name(), directory)
				}
			}
		}
		return 0
	case "show", "path":
		name := ""
		if len(argv) > 1 {
			name = argv[1]
		} else {
			name = strings.TrimSpace(readText(active))
		}
		path := personaPath(name, personas, globalPersonas)
		if path == "" {
			return fatal(fmt.Errorf("no SOUL.md found for persona %q", name))
		}
		if argv[0] == "path" {
			fmt.Println(path)
			return 0
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fatal(err)
		}
		fmt.Print(string(raw))
		return 0
	case "use":
		if len(argv) < 2 {
			return usage("orchestrator persona use NAME")
		}
		if !safeMemoryName(argv[1]) {
			return fatal(fmt.Errorf("persona name must match ^[a-zA-Z0-9._-]+$"))
		}
		source := personaPath(argv[1], personas, globalPersonas)
		if source == "" {
			return fatal(fmt.Errorf("no SOUL.md found for persona %q", argv[1]))
		}
		_ = os.MkdirAll(personas, 0o700)
		_ = os.WriteFile(active, []byte(argv[1]+"\n"), 0o600)
		_ = os.Remove(filepath.Join(root, "SOUL.md"))
		relative, _ := filepath.Rel(root, source)
		if err := os.Symlink(relative, filepath.Join(root, "SOUL.md")); err != nil {
			raw, _ := os.ReadFile(source)
			_ = os.WriteFile(filepath.Join(root, "SOUL.md"), raw, 0o600)
		}
		return 0
	case "clear":
		_ = os.Remove(active)
		_ = os.Remove(filepath.Join(root, "SOUL.md"))
		_ = os.WriteFile(filepath.Join(root, "SOUL.md"), []byte("# No Active Persona\n\nNo orchestrator persona is active. Run `repowire orchestrator persona use <name>` to select one.\n"), 0o600)
		return 0
	default:
		return usage("orchestrator persona <list|show|path|use|clear>")
	}
}

func personaPath(name string, roots ...string) string {
	if !safeMemoryName(name) {
		return ""
	}
	for _, root := range roots {
		path := filepath.Join(root, name, "SOUL.md")
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

func readText(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}
