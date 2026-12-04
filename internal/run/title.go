package run

import (
	"os"
	"syscall"
)

// titleEnv marks a process that already re-executed to get its name, so the
// rename happens once.
const titleEnv = "KANDOR_TITLE_SET"

// SetProcessTitle renames the running process to title.  Linux fixes a
// process's argument area at exec time, so the name is replaced by
// re-executing the same binary with title as argv[0].  tmux and ps read that
// name from /proc/PID/cmdline; the re-exec keeps the PID, the working
// directory and the open descriptors, so nothing else changes.  A failed
// re-exec only costs the cosmetic name.
func SetProcessTitle(title string) {
	if os.Getenv(titleEnv) != "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	argv := append([]string{title}, os.Args[1:]...)
	env := append(os.Environ(), titleEnv+"=1")
	_ = syscall.Exec(exe, argv, env)
}
