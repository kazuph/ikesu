package macdialog

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// Only a bridge the server started itself may answer command approvals
// (the server checks it, so a process in a pane cannot pose as the person).
// A bridge started any other way (by `ikesu mac-dialog install` from a pane,
// say) shows decisions but every approval fails with permission_denied.
// Such a bridge asks `ikesu guard bridge-refresh` to replace it with one the
// server starts; the panel then opens again with what was chosen and typed.

// selfRefreshMarker records the last replacement this bridge asked for, so a
// replacement that is itself unregistered does not ask again in a loop.
const selfRefreshMarker = "self-refresh"

// selfRefreshQuiet is how long after one request no other is made.
const selfRefreshQuiet = 2 * time.Minute

// unregisteredAnswerError reports whether an answer failed because this
// bridge is not one the server started.
func unregisteredAnswerError(detail string) bool {
	return strings.Contains(detail, "permission_denied") &&
		strings.Contains(detail, "authenticated client outside all panes")
}

// bridgeRegistered asks the server whether pid is a bridge it started. ok is
// false when the server cannot be asked.
func bridgeRegistered(ctx context.Context, socket string, pid int) (registered, ok bool) {
	if socket == "" {
		return false, false
	}
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
	if err != nil {
		return false, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	req := api.Request{ID: "mac-dialog:bridge-status", Method: api.MethodGuardBridgeStatus, Params: api.MarshalParams(api.GuardBridgeStatusParams{PID: pid})}
	if err := api.WriteRequest(conn, req); err != nil {
		return false, false
	}
	resp, err := api.ReadResponse(bufio.NewReader(conn))
	if err != nil || resp.Err != nil {
		return false, false
	}
	var result api.GuardBridgeStatusResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return false, false
	}
	return result.Registered, true
}

// requestReplacement starts `ikesu guard bridge-refresh` in its own session,
// so it outlives this bridge, which it stops. False when a request was made
// within selfRefreshQuiet or the command cannot start.
func requestReplacement(ikesuBin, stateDir, reason string, logFn func(string)) bool {
	if ikesuBin == "" || stateDir == "" {
		return false
	}
	marker := filepath.Join(stateDir, selfRefreshMarker)
	if info, err := os.Stat(marker); err == nil && time.Since(info.ModTime()) < selfRefreshQuiet {
		logFn(fmt.Sprintf("%s。少し前に入れ替えを頼んだばかりなので、今回は頼みません（ikesu guard bridge-refresh で直せます）", reason))
		return false
	}
	if err := os.WriteFile(marker, []byte(time.Now().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		logFn(fmt.Sprintf("入れ替えの記録を書けません: %v", err))
		return false
	}
	cmd := exec.Command(ikesuBin, "guard", "bridge-refresh")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		logFn(fmt.Sprintf("%s。入れ替えを始められません: %v", reason, err))
		return false
	}
	go func() { _ = cmd.Wait() }()
	logFn(fmt.Sprintf("%s。サーバーが起動するブリッジへ入れ替えます", reason))
	return true
}
