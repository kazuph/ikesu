package guard

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/kazuph/ikesu/internal/childenv"
)

// JobVerdict は、guard の効いたペインから頼まれた job（ikesu run）の argv を、ペインで打った行と
// 同じ規則で判定する（BUG-1、2026-12-14）。job はサーバーの子として走り、ペインのシムも行の判定も
// 通らないので、job を始める前にサーバーがこの判定を掛ける。
//
// job は人の確認を待てないので、申請文・一時許可・1日許可・space 許可・ペインの中の L1 の自動許可は
// 使わない。呼び出し側は allow 以外（ask・block・deny）を全部断る（fail closed）。解析できない
// argv は L3 の ask にする。
func JobVerdict(c Config, cwd string, argv []string) Verdict {
	if len(argv) == 0 {
		return askAt("job-argv", "空の job は判定できません", TierL3, DestUnknown)
	}
	quoted := make([]string, len(argv))
	for n, a := range argv {
		quoted[n] = quote(a)
	}
	env := EnvMap(childenv.Scrub(os.Environ()))
	i := Input{Cwd: cwd, LaunchCwd: cwd, Env: env}
	_, v, err := lineVerdict(c, i, strings.Join(quoted, " "))
	if err != nil {
		return askAt("job-argv", "job の argv を安全に判定できません: "+err.Error(), errTier(err), DestUnknown)
	}
	if v.Decision == "" {
		return askAt("job-argv", "job の argv を判定できません", TierL3, DestUnknown)
	}
	return v
}

// JobEnv は、guard の効いたペイン（pane）の代わりに走る job の子プロセスへ渡す guard の環境。
// ペインの子と同じシムのフォルダを PATH の先頭に置き、同じ目印（markerPath）を指す。job はペインの外の
// プロセスなので、シムはペインの外の目印つきのプロセス（ペインから離れた子と同じ扱い）として判定する。
// env は childenv.Scrub 済みの環境。
func JobEnv(env []string, root, markerPath string, m Marker) []string {
	pane := strings.TrimSuffix(filepath.Base(markerPath), ".json")
	a := &Assets{Root: root, Pane: pane, Bin: filepath.Join(root, "guard", "bin", pane), MarkerPath: markerPath}
	out := EnvMap(env)
	out["IKESU_PANE_ID"] = m.Pane
	out["IKESU_GUARD_BIN"] = a.Bin
	out["IKESU_GUARD_MARKER"] = a.MarkerPath
	out["IKESU_GUARD_LAUNCH_CWD"] = m.Cwd
	out["IKESU_GUARD_EXECUTABLE"] = a.RuntimePath()
	if m.Socket != "" {
		out["IKESU_SOCKET_PATH"] = m.Socket
		out["IKESU_SOCKET_PATH_EXPLICIT"] = "1"
	}
	if m.Policy != nil && m.Policy.EffectiveMode() == "enforce" {
		out["IKESU_GUARD_ENFORCING"] = "1"
	} else {
		delete(out, "IKESU_GUARD_ENFORCING")
	}
	out["PATH"] = a.Bin + string(os.PathListSeparator) + out["PATH"]
	return environment(out)
}

// PaneMarker は、ペインの目印ファイルを読む。active が false なら、そのペインに guard は掛かって
// いない（AI のいないペインなど）。目印が壊れているときは err を返す（呼び出し側は止める）。
func PaneMarker(markerPath, pane string) (m Marker, active bool, err error) {
	if markerPath == "" {
		return Marker{}, false, nil
	}
	if _, statErr := os.Stat(markerPath); os.IsNotExist(statErr) {
		return Marker{}, false, nil
	}
	return ReadMarker(Input{Env: map[string]string{"IKESU_GUARD_MARKER": markerPath, "IKESU_PANE_ID": pane}})
}
