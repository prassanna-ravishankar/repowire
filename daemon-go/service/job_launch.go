package service

import (
	"fmt"
	"strings"
)

// codexRegistrationCommand supplies the native TUI PROMPT only when absent.
// Codex 0.172 skips its optional update menu for a nonempty initial prompt;
// unlike a top-level -c override, this keeps the shared App Server contract.
// Unknown CLI/shell shapes fail closed rather than guessing where PROMPT goes.
func codexRegistrationCommand(command, warmup string) (string, error) {
	fail := func() (string, error) {
		return "", fmt.Errorf("Codex job command has an ambiguous initial prompt; use a plain TUI command or explicit resume session")
	}
	words, ok := splitShellWords(command)
	prog := programIndex(words)
	if !ok || prog >= len(words) || isFlag(words[prog].Value) || warmup == "" {
		return fail()
	}
	for _, w := range words {
		if !literalJobShellWord(w.Raw) {
			return fail()
		}
	}
	var positionals []int
	resume, delimited := false, false
	flags := set("--dangerously-bypass-approvals-and-sandbox", "--yolo", "--no-alt-screen", "--worktree")
	for i := prog + 1; i < len(words); i++ {
		v := words[i].Value
		if !delimited && v == "--" {
			delimited = true
			continue
		}
		if !delimited && isFlag(v) {
			name, _, attached := strings.Cut(v, "=")
			if !strings.HasPrefix(v, "--") && len(v) > 2 && codexValueFlags[v[:2]] {
				name = v[:2]
				attached = true
			}
			// Images are variadic; without reproducing clap we cannot identify its
			// final image versus PROMPT. Last/session-picker selectors are ambiguous too.
			if name == "-i" || name == "--image" || codexResumeSelectors[name] {
				return fail()
			}
			if codexValueFlags[name] {
				if !attached {
					if i+1 >= len(words) || words[i+1].Value == "--" {
						return fail()
					}
					i++
				}
				continue
			}
			if flags[name] && !attached {
				continue
			}
			return fail()
		}
		if !resume && len(positionals) == 0 && !delimited && v == "resume" {
			resume = true
			continue
		}
		if !resume && len(positionals) == 0 && !delimited && codexJobSubcommand(v) {
			return fail()
		}
		positionals = append(positionals, i)
	}
	prompt := -1
	if resume {
		// The job resume builder supplies an explicit session id. Never turn the
		// registration warmup into a selector for an interactive session picker.
		if len(positionals) < 1 || len(positionals) > 2 || words[positionals[0]].Value == "" {
			return fail()
		}
		if len(positionals) == 2 {
			prompt = positionals[1]
		}
	} else {
		if len(positionals) > 1 {
			return fail()
		}
		if len(positionals) == 1 {
			prompt = positionals[0]
		}
	}
	if prompt >= 0 {
		if words[prompt].Value != "" {
			return command, nil
		} // preserve configured PROMPT
		words[prompt] = wordsFromValues([]string{warmup})[0]
	} else {
		words = append(words, wordsFromValues([]string{warmup})...)
	}
	return joinShellWords(words), nil
}

func codexJobSubcommand(s string) bool {
	return set("agents", "mcp", "exec", "e", "review", "login", "logout", "plugin", "app-server", "remote-control", "app", "completion", "update", "doctor", "sandbox", "debug", "apply", "resume", "queue", "archive", "delete", "migrate-rollouts", "migrate-nfs-db", "unarchive", "fork", "cloud", "exec-server", "features", "help")[s]
}

// Preserve quoted literals, but do not infer argv after shell expansion,
// redirection, operators or globbing. Escaped characters remain literal.
func literalJobShellWord(raw string) bool {
	var quote rune
	escaped := false
	for _, r := range raw {
		if escaped {
			escaped = false
			continue
		}
		if quote == '\'' {
			if r == '\'' {
				quote = 0
			}
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if r == '$' || r == '`' {
			return false
		}
		if quote == '"' {
			if r == '"' {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if strings.ContainsRune(";|&<>*?[{}()~#\n\r", r) {
			return false
		}
	}
	return quote == 0 && !escaped
}
