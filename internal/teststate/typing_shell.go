package teststate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TypingShell writes an interactive shell for $SHELL and an agy command on
// that shell's PATH. The shell answers the login PATH query (-lic) with a PATH
// that holds agy. Started in a pane, it prints TYPING_SHELL_STARTED, then
// loops: it takes the terminal out of canonical mode like a line editor,
// prints the prompt "typing-shell$ ", reads one line, prints
// TYPING_SHELL_READ:[line], runs the line, and prints TYPING_SHELL_BACK. agy
// prints AGY_RAN:[its arguments], stays for agyRun, and prints AGY_EXITED.
func TypingShell(t *testing.T, agyRun string) (shell, agy string) {
	t.Helper()
	dir := TempDir(t)
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	shell, agy = filepath.Join(dir, "shell"), filepath.Join(bin, "agy")
	path := bin + ":/usr/bin:/bin"
	shellScript := fmt.Sprintf(`#!/bin/sh
export PATH='%s'
case "$1" in -lic) printf '\000%%s\000' "$PATH"; exit 0;; esac
printf 'TYPING_SHELL_STARTED\n'
while :; do
	/bin/stty -icanon -echo
	printf 'typing-shell$ '
	IFS= read -r line || exit 0
	/bin/stty icanon echo
	printf '\nTYPING_SHELL_READ:[%%s]\n' "$line"
	eval "$line"
	printf 'TYPING_SHELL_BACK\n'
done
`, path)
	agyScript := fmt.Sprintf("#!/bin/sh\nprintf 'AGY_RAN:[%%s]\\n' \"$*\"\n/bin/sleep %s\nprintf 'AGY_EXITED\\n'\n", agyRun)
	if err := os.WriteFile(shell, []byte(shellScript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agy, []byte(agyScript), 0o700); err != nil {
		t.Fatal(err)
	}
	return shell, agy
}
