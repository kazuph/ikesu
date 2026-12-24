package server

import (
	"context"
	"os/exec"
	"strconv"
	"time"
)

// desktopAppRequirement は、配布している Ikesu.app の署名（scripts/package_mac_client.py と同じ証明書）。
const desktopAppRequirement = `=anchor apple generic and identifier "com.kazuph.ikesu.client" and certificate leaf[subject.OU] = "67M8FDFZ28" and certificate leaf[subject.CN] = "Developer ID Application: KAZUHIRO HOMMA (67M8FDFZ28)"`

// verifyDesktopApp は、動いているプロセス pid のコードの署名を確かめる（ファイルではなく、
// カーネルが読み込んだコードを見る）。
func verifyDesktopApp(pid int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "-R", desktopAppRequirement, strconv.Itoa(pid)).Run() == nil
}
