package service

import (
	"fmt"

	"github.com/repowire/repowire/daemon-go/proto"
)

// unattendedJobCommand suppresses only Codex's optional startup update menu
// for this launch. An unattended worker cannot answer it before registration.
// Keep configured shell words intact and put the CLI override last, before
// any positional-only delimiter. No persistent Codex configuration is edited.
func unattendedJobCommand(command string, backend proto.AgentType) (string, error) {
	if backend != proto.AgentCodex {
		return command, nil
	}
	words, ok := splitShellWords(command)
	if !ok || programIndex(words) >= len(words) {
		return "", fmt.Errorf("invalid Codex job launch command")
	}
	end := endOfOptions(words, programIndex(words)+1)
	out := append(append(append([]shellWord{}, words[:end]...), wordsFromValues([]string{"-c", "check_for_update_on_startup=false"})...), words[end:]...)
	return joinShellWords(out), nil
}
