package cli

import (
	"fmt"
	"os"
	"strconv"

	"github.com/kazuph/ikesu/internal/sandbox"
)

// guardSandbox は `ikesu guard sandbox [--write DIR]... [--net] [--port N]... -- <cmd> [args...]`。
// コマンドを、書き込みは作業ツリー（と一時フォルダ、--write のフォルダ）の中だけ、外への通信は
// 止めた箱の中で走らせる（試作。Linux は Landlock、macOS は Seatbelt）。
func (r *runner) guardSandbox(a []string) int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 1
	}
	p := sandbox.Policy{Write: sandbox.DefaultWrite(cwd), Protect: sandbox.DefaultProtect(cwd)}
	for len(a) > 0 && a[0] != "--" {
		switch a[0] {
		case "--net":
			p.Network, a = true, a[1:]
			continue
		case "--write", "--port":
			if len(a) < 2 {
				return usageErr(r, "guard sandbox "+a[0]+" requires a value")
			}
			if a[0] == "--write" {
				p.Write = append(p.Write, a[1])
			} else {
				n, err := strconv.ParseUint(a[1], 10, 16)
				if err != nil || n == 0 {
					return usageErr(r, "--port requires a port number")
				}
				p.Ports = append(p.Ports, uint16(n))
			}
			a = a[2:]
			continue
		}
		return usageErr(r, "unknown guard sandbox option: "+a[0])
	}
	if len(a) < 2 {
		return usageErr(r, "guard sandbox requires -- <cmd>")
	}
	err = sandbox.Exec(p, a[1:], os.Environ())
	fmt.Fprintln(r.errOut(), "guard sandbox:", err)
	return 1
}
