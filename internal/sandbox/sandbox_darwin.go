package sandbox

import "syscall"

const sandboxExec = "/usr/bin/sandbox-exec"

// Exec は、sandbox-exec の中で argv を走らせる（戻るのは失敗したときだけ）。
func Exec(p Policy, argv []string, env []string) error {
	if _, err := lookPath(argv[0]); err != nil {
		return err
	}
	args := append([]string{sandboxExec, "-p", Profile(p)}, argv...)
	return syscall.Exec(sandboxExec, args, env)
}
