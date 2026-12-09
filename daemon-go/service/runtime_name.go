package service

// runtimeNames are the runtimes as a person reads them, the same map as the
// web dashboard's runtimeName and the iOS app's Runtime.names: keep the three
// in step.
var runtimeNames = map[string]string{
	"claude-code": "Claude Code",
	"codex":       "Codex",
	"opencode":    "OpenCode",
	"pi":          "Pi",
	"antigravity": "Antigravity",
}

// RuntimeName is a backend id as its product's name ("Claude Code"); an id
// it does not know is returned as it is.
func RuntimeName(backend string) string {
	if name, ok := runtimeNames[backend]; ok {
		return name
	}
	return backend
}
