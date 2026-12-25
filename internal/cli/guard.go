package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/guard"
	"github.com/kazuph/ikesu/internal/platform"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func (r *runner) guardCLI(a []string) int {
	if len(a) > 0 && a[0] == "line" {
		// 実行時の見張りから呼ばれる guard line は、標準エラーが捨てられていても止めた理由が
		// 届くよう、本人確認の失敗なども含めて StopOutput を通して書く。
		stop := guard.NewStopOutput(r.errOut(), r.out(), lineStdoutID(a[1:]))
		inner := &runner{o: r.o}
		inner.o.Stderr = stop
		code := inner.guardCommand(a)
		stop.Finish(code != 0 && code != guardLineTrapDeferred && code != guardLineTrapUnsteady)
		return code
	}
	if len(a) > 0 && a[0] == "exec" {
		// 包み関数から呼ばれる guard exec も、行の判定を省いた行では止める役になる。guard line と
		// 同じく、標準エラーが捨てられていても止めた理由が届くようにする。判定の結果が出たら
		// （コマンドを走らせる前に）たまった出力を出す（guardCommand の中で Finish する）。
		// 止めたシェルの PID は、走らせるコマンドへ引き継がない。
		stopShell := os.Getenv("IKESU_GUARD_STOP_SHELL")
		os.Unsetenv("IKESU_GUARD_STOP_SHELL")
		stop := guard.NewStopOutput(r.errOut(), r.out(), execStdoutID(a[1:], r.o.getenv("IKESU_GUARD_STDOUT_ID")))
		inner := &runner{o: r.o}
		inner.o.Stderr = stop
		code := inner.guardCommand(a)
		stop.Finish(code != 0)
		if code != 0 && !inner.guardExecStarted {
			stopGuardedShell(stopShell)
		}
		return code
	}
	if len(a) > 1 && a[0] == "refresh" && a[1] == "--stdout-fd" {
		// 起動ファイルが渡した記述子（シェルの起動時の標準出力）の FDIdentity を、
		// 世代のあとの行に添える。
		id := guard.NoStdoutIdentity
		if len(a) > 2 {
			if fd, err := strconv.Atoi(a[2]); err == nil && fd > 2 {
				id = guard.FDIdentityOf(fd)
			}
		}
		var gen bytes.Buffer
		inner := &runner{o: r.o}
		inner.o.Stdout = &gen
		code := inner.guardCommand([]string{"refresh"})
		if code == 0 {
			fmt.Fprint(r.out(), gen.String()+"\n"+id)
		}
		return code
	}
	return r.guardCommand(a)
}

// execStdoutID は guard exec の止めた理由を標準出力へ写す相手。--stdout-id が無く、包み関数から
// （--via shell-func）呼ばれたときは、見張られた非対話シェルが渡す IKESU_GUARD_STDOUT_ID を使う。
func execStdoutID(a []string, env string) string {
	if id := lineStdoutID(a); id != guard.NoStdoutIdentity {
		return id
	}
	for k := 0; k+1 < len(a) && a[k] != "--"; k++ {
		if a[k] == "--via" && a[k+1] == "shell-func" && env != "" {
			return env
		}
	}
	return guard.NoStdoutIdentity
}

// stopGuardedShell は、行の判定を省いた行の包み関数から渡されたシェル（IKESU_GUARD_STOP_SHELL）を
// 止める。行の判定で止めたときにシェルごと止めるのと同じにする。この guard exec から上へ親を
// たどり、そのシェルが見つかったときだけ、そこまでの途中のプロセス（パイプラインや ( … ) の
// サブシェル。どれもそのシェルが fork したもの）とそのシェルを止める。見つからなければ何もしない。
func stopGuardedShell(value string) {
	target, err := strconv.Atoi(value)
	if err != nil || target <= 1 {
		return
	}
	var chain []int
	for cur, depth := os.Getppid(), 0; cur > 1 && depth < 32; depth++ {
		chain = append(chain, cur)
		if cur == target {
			for _, pid := range chain {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			return
		}
		next := parentOf(cur)
		if next == cur {
			return
		}
		cur = next
	}
}

// parentOf は pid の親の PID（分からなければ 0）。
func parentOf(pid int) int {
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		// comm は括弧の中で空白を含みうるので、最後の ) の後から読む。
		text := string(data)
		if k := strings.LastIndexByte(text, ')'); k >= 0 {
			if fields := strings.Fields(text[k+1:]); len(fields) > 1 {
				if ppid, err := strconv.Atoi(fields[1]); err == nil {
					return ppid
				}
			}
		}
	}
	return platform.PPID(pid)
}

// lineStdoutID は guard line の引数のうち、-- より前の --stdout-id の値。
func lineStdoutID(a []string) string {
	for k := 0; k+1 < len(a) && a[k] != "--"; k++ {
		if a[k] == "--stdout-id" {
			return a[k+1]
		}
	}
	return guard.NoStdoutIdentity
}

// Exit statuses of guard line for an allowed line that registers a trap: one
// the shell hook must have judged again when it runs, and one that may change
// values, next to which no trap is let through that way.
const (
	guardLineTrapDeferred = 10
	guardLineTrapUnsteady = 11
)

// runningClaudeRoot is the settings folder of the Claude Code this guard runs
// under, read from that process itself. The outermost one counts: a line an
// agent runs can start another "claude" below it, but not above it.
func runningClaudeRoot() string {
	root := ""
	for pid, depth := os.Getppid(), 0; pid > 1 && depth < 64; depth++ {
		if isClaudeProcess(platform.ProcName(pid), platform.ProcArgs(pid)) {
			root = guard.ClaudeConfigDir(guard.EnvMap(platform.ProcEnviron(pid)))
		}
		parent, _, err := guard.ApprovalProcess(pid)
		if err != nil || parent == pid {
			break
		}
		pid = parent
	}
	return root
}

// A shell whose arguments mention claude only starts it.
func isClaudeProcess(name string, argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch strings.TrimPrefix(filepath.Base(argv[0]), "-") {
	case "sh", "bash", "zsh", "dash", "fish", "tmux":
		return false
	}
	id, _ := detect.IdentifyJob(detect.Job{Processes: []detect.JobProcess{{PID: 1, Name: name, Argv: argv}}})
	return id == "claude"
}

func (r *runner) guardCommand(a []string) int {
	if len(a) == 0 || a[0] == "--help" || a[0] == "-h" {
		fmt.Fprintln(r.out(), "ikesu guard exec -- <cmd> [args...]\nikesu guard line -- <command line>\nikesu guard claude-prefix -- <command line>\nikesu guard check -- <cmd> [args...] [--cwd DIR] [--launch-dir DIR]\nikesu guard log [--lines N] [--json]\nikesu guard compare [--guard-log PATH] [--ai-guard-log PATH] [--window SEC] [--since EPOCH]\nikesu guard audit [--since 7d] [--json] [--html PATH] [--top N] [--replay] [--sandbox]\nikesu guard sandbox [--write DIR]... [--net] [--port N]... -- <cmd> [args...]\nikesu guard grants [--revoke <space> [class] | --revoke-all]\nikesu guard approver init|show|machine-id|list|trust|remove\nikesu guard bridge-refresh\nikesu guard status")
		return 0
	}
	sub := a[0]
	if sub == "grants" {
		return r.guardGrants(a[1:])
	}
	if sub == "approver" {
		return r.guardApprover(a[1:])
	}
	if sub == "bridge-refresh" {
		if len(a) != 1 {
			return usageErr(r, "guard bridge-refresh takes no arguments")
		}
		if err := r.restartUpgradedBridges(r.o.Version, r.out()); err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		return 0
	}
	var spaceIdentity *api.GuardIdentityResult
	var outside *guard.Marker
	var identity *api.GuardIdentityContext
	if sub == "refresh" || sub == "exec" || sub == "line" || sub == "claude-prefix" {
		input := guard.Input{Command: "ikesu", Args: append([]string{"guard"}, a...), Env: guard.EnvMap(os.Environ())}
		if input.Env["IKESU_GUARD_MARKER"] != "" {
			var err error
			outside, identity, spaceIdentity, err = r.guardIdentity(input)
			if err != nil {
				fmt.Fprintln(r.errOut(), "❌ 実行を停止しました: guard の本人確認に失敗しました:", err)
				return 1
			}
			input.VerifiedOutside = outside
		}
		if sub == "refresh" {
			generation, err := guard.StartupGeneration(input)
			if err != nil {
				guard.RejectStartup(input, err, r.errOut())
				return 1
			}
			fmt.Fprint(r.out(), generation)
			return 0
		}
		if err := guard.RefreshStartup(input); err != nil {
			guard.RejectStartup(input, err, r.errOut())
			return 1
		}
	}
	a = a[1:]
	var c config.Config
	var e error
	if (sub != "exec" && sub != "line" && sub != "claude-prefix") || os.Getenv("IKESU_GUARD_MARKER") == "" {
		c, e = config.Load()
		if e != nil {
			fmt.Fprintln(r.errOut(), e)
			return 1
		}
	}
	root := r.guardStateRoot()
	cwd, _ := os.Getwd()
	launch := r.o.getenv("IKESU_GUARD_LAUNCH_CWD")
	via := "shim"
	viaGiven := false
	i := guard.Input{Cwd: cwd, LaunchCwd: launch, Env: guard.EnvMap(os.Environ()), VerifiedOutside: outside, SpaceIdentity: spaceIdentity}
	i.ClaudeRoot = sync.OnceValue(runningClaudeRoot)
	// Generated entries pin the marker path. Keep diagnostics with that pane's
	// assets even when its shell still carries the pre-handoff state directory.
	if marker := i.Env["IKESU_GUARD_MARKER"]; marker != "" && (sub == "exec" || sub == "line" || sub == "claude-prefix") {
		root = filepath.Dir(filepath.Dir(filepath.Dir(marker)))
	}
	await := func(p api.DecisionCreateParams, timeout time.Duration) (api.Decision, error) {
		p.GuardContext = identity
		marker, active, err := guard.ReadMarker(i)
		if err != nil {
			return api.Decision{}, err
		}
		if !active {
			return api.Decision{}, fmt.Errorf("承認先の目印がありません")
		}
		next := r.viaMarker(marker.Socket)
		decision, err := next.guardAwait(p, timeout)
		if err != nil || identity == nil {
			return decision, err
		}
		_, current, currentSpace, err := r.guardIdentity(guard.Input{Env: guard.EnvMap(os.Environ())})
		changed := err != nil || *current != *identity
		if decision.IsApproval() && api.GuardSpaceDuration(*decision.Answer.OptionID) != 0 {
			changed = changed || decision.GuardSpace == nil || currentSpace == nil ||
				currentSpace.WorkspaceID != decision.GuardSpace.WorkspaceID ||
				currentSpace.WorkspaceGeneration != decision.GuardSpace.WorkspaceGeneration
			if changed {
				i.RevokeApproval(decision.DecisionID)
			}
		}
		if err != nil {
			return decision, err
		}
		if changed {
			return decision, fmt.Errorf("guard identity changed while waiting")
		}
		return decision, nil
	}

	i.ApprovedInvocation = func(hash, rule string) bool {
		marker, active, err := guard.ReadMarker(i)
		if err != nil || !active {
			return false
		}
		next := r.viaMarker(marker.Socket)
		data, err := next.request("cli:guard:approved", api.MethodDecisionGuardApproved, api.GuardApprovedParams{GuardExecutionClaim: api.GuardExecutionClaim{CommandHash: hash, Rule: rule}, PaneID: marker.Pane})
		if err != nil {
			return false
		}
		var response api.Response
		if json.Unmarshal(data, &response) != nil || response.Err != nil {
			return false
		}
		var result api.GuardApprovedResult
		return json.Unmarshal(response.Result, &result) == nil && result.Approved
	}

	i.RevokeApproval = func(id string) bool {
		marker, active, err := guard.ReadMarker(i)
		if err != nil || !active || id == "" {
			return false
		}
		next := r.viaMarker(marker.Socket)
		data, err := next.request("cli:guard:revoke", api.MethodDecisionGuardRevoke, api.GuardRevokeParams{DecisionID: id, PaneID: marker.Pane})
		if err != nil {
			return false
		}
		var response api.Response
		if json.Unmarshal(data, &response) != nil || response.Err != nil {
			return false
		}
		var result api.GuardRevokeResult
		return json.Unmarshal(response.Result, &result) == nil && result.Revoked
	}

	writeJSON := func(v any) int {
		enc := json.NewEncoder(r.out())
		enc.SetIndent("", "  ")
		if e := enc.Encode(v); e != nil {
			fmt.Fprintln(r.errOut(), e)
			return 1
		}
		return 0
	}
	if sub == "claude-prefix" {
		i.LineVia = "claude-prefix"
		if len(a) > 0 && a[0] == "--" {
			a = a[1:]
		}
		if len(a) != 1 {
			i.Command, i.Args = "ikesu", append([]string{"guard", "claude-prefix", "--"}, a...)
			guard.Authorize(c.GuardConfig(), root, i, "line", r.errOut(), await)
			return usageErr(r, "guard claude-prefix requires exactly one command line")
		}
		line := a[0]
		if harness, ok := guard.PrepareClaudeHarness(root, i, line); ok {
			if prefix := harness.Env["IKESU_GUARD_CLAUDE_PREFIX_ORIG"]; prefix != "" {
				harness.Command, harness.Args = prefix, []string{line}
			} else {
				harness.Command = harness.Env["SHELL"]
				if harness.Command == "" {
					harness.Command = "/bin/sh"
				}
				harness.Args = []string{"-c", line}
			}
			if err := guard.Execute(harness); err != nil {
				fmt.Fprintln(r.errOut(), err)
				return 1
			}
			return 0
		}
		i = guard.PrepareClaudeBashEnv(i)
		i.Command, i.Args = line, nil
		if !guard.AuthorizeLine(c.GuardConfig(), root, i, guard.ClaudePrefixLine(i, line), r.errOut(), await) {
			return 1
		}
		if prefix := i.Env["IKESU_GUARD_CLAUDE_PREFIX_ORIG"]; prefix != "" {
			i.Command, i.Args = prefix, []string{line}
			i.OpaquePrefix = true
			if !guard.AuthorizeLine(c.GuardConfig(), root, i, shellQuote(prefix)+" "+shellQuote(line), r.errOut(), await) {
				return 1
			}
		} else {
			i.Command = i.Env["SHELL"]
			if i.Command == "" {
				i.Command = "/bin/sh"
			}
			i.Args = []string{"-c", guard.ClaudeExecutionLine(i, line)}
		}
		if err := guard.Execute(i); err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		return 0
	}
	if sub == "status" {
		v, e := guard.Status(c.GuardConfig(), root, i)
		if e != nil {
			fmt.Fprintln(r.errOut(), e)
			return 1
		}
		issues, e := guard.CoverageIssues(root)
		if e != nil {
			fmt.Fprintln(r.errOut(), e)
			return 1
		}
		for _, issue := range issues {
			fmt.Fprintln(r.errOut(), issue.String())
		}
		return writeJSON(v)
	}
	if sub == "compare" {
		o := guard.CompareOptions{GuardLog: filepath.Join(root, "guard", "decisions.jsonl"), AILog: filepath.Join(i.Env["HOME"], ".ai_extreme_confirm.log")}
		for len(a) > 0 {
			if len(a) < 2 {
				return usageErr(r, "guard compare option requires a value")
			}
			flag, value := a[0], a[1]
			a = a[2:]
			switch flag {
			case "--guard-log":
				o.GuardLog = value
			case "--ai-guard-log":
				o.AILog = value
			case "--window", "--since":
				n, e := strconv.ParseInt(value, 10, 64)
				if e != nil || n < 0 {
					return usageErr(r, "guard compare requires a nonnegative integer")
				}
				if flag == "--window" {
					o.Window = &n
				} else {
					o.Since = n
				}
			default:
				return usageErr(r, "unknown guard compare option")
			}
		}
		code, e := guard.Compare(o, r.out())
		if e != nil {
			fmt.Fprintln(r.errOut(), e)
			return 1
		}
		return code
	}
	if sub == "audit" {
		return r.guardAudit(c.GuardConfig(), root, a)
	}
	if sub == "sandbox" {
		return r.guardSandbox(a)
	}
	if sub == "log" {
		return r.guardLog(root, a)
	}
	if sub != "check" && sub != "exec" && sub != "line" {
		return usageErr(r, "unsupported guard operation: "+sub)
	}
	var argv []string
	var shellPID string
	after := false
	for len(a) > 0 {
		flag := a[0]
		if flag == "--" && !after {
			after = true
			a = a[1:]
			continue
		}
		option := flag == "--cwd" || flag == "--launch-dir" || flag == "--launch-cwd" || flag == "--via" || flag == "--shell-pid" && sub == "line" || (flag == "--trap-text" || flag == "--trap-state" || flag == "--function-names" || flag == "--function-bodies") && sub == "line" || flag == "--stdout-id" && (sub == "line" || sub == "exec")
		if option && (sub == "check" || !after) {
			if len(a) < 2 {
				return usageErr(r, "guard option requires a value")
			}
			switch flag {
			case "--cwd":
				i.Cwd = a[1]
			case "--launch-dir", "--launch-cwd":
				i.LaunchCwd = a[1]
			case "--via":
				via = a[1]
				viaGiven = true
			case "--shell-pid":
				shellPID = a[1]
			case "--trap-text":
				i.TrapText = a[1] == "1"
			case "--trap-state":
				i.HasDeferredTrap = strings.Contains(a[1], "deferred")
				i.HasUnsteadyTrap = strings.Contains(a[1], "unsteady")
			case "--function-names":
				i.FunctionNames = a[1]
			case "--function-bodies":
				i.FunctionBodies = a[1]
			}
			a = a[2:]
			continue
		}
		argv = append(argv, flag)
		a = a[1:]
	}
	if len(argv) == 0 {
		return usageErr(r, "guard requires a command")
	}
	i.Command = argv[0]
	i.Args = argv[1:]
	if sub == "check" {
		return writeJSON(guard.Evaluate(c.GuardConfig(), i))
	}
	if sub == "line" {
		trapDeferred, trapUnsteady := false, false
		if viaGiven {
			i.LineVia = via
		}
		if via == "bash-debug" {
			i = guard.WithShellVariables(i, os.Stdin)
			i = guard.WithShellPID(i, shellPID)
			i.TrapDeferred, i.TrapUnsteady = &trapDeferred, &trapUnsteady
		}
		i.ShellParentDirenv = func() (string, string) { return guard.ShellParentDirenv(shellPID) }
		if len(argv) != 1 {
			return usageErr(r, "guard line requires one command line")
		}
		if !guard.AuthorizeLine(c.GuardConfig(), root, i, argv[0], r.errOut(), await) {
			return 1
		}
		if trapDeferred {
			return guardLineTrapDeferred
		}
		if trapUnsteady {
			return guardLineTrapUnsteady
		}
		return 0
	}
	if sub == "exec" && via == "shim" {
		if err := guard.CheckShimRecursion(i); err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
	}
	allowed := guard.Authorize(c.GuardConfig(), root, i, via, r.errOut(), await)
	if stop, ok := r.o.Stderr.(*guard.StopOutput); ok {
		// 通したときは、たまった出力をコマンドを走らせる前に出す（コマンドの出力より先に）。
		stop.Finish(!allowed)
	}
	if !allowed {
		return 1
	}
	r.guardExecStarted = true
	if e = guard.Execute(i); e != nil {
		fmt.Fprintln(r.errOut(), e)
		return 1
	}
	return 0
}

func (r *runner) guardAwait(p api.DecisionCreateParams, timeout time.Duration) (api.Decision, error) {
	data, e := r.request("cli:guard:create", api.MethodDecisionCreate, p)
	if e != nil {
		return api.Decision{}, e
	}
	var response api.Response
	if e = json.Unmarshal(data, &response); e != nil {
		return api.Decision{}, e
	}
	if response.Err != nil {
		return api.Decision{}, response.Err
	}
	var created api.DecisionResult
	if e = json.Unmarshal(response.Result, &created); e != nil {
		return api.Decision{}, e
	}
	ms := uint64(timeout / time.Millisecond)
	// 作った後の待ちで失敗したときも、作った判断待ちの ID は返す（人に出た可能性を記録に残すため）。
	data, e = r.request("cli:guard:wait", api.MethodDecisionWait, api.DecisionWaitParams{DecisionID: created.Decision.DecisionID, TimeoutMS: &ms})
	if e != nil {
		return api.Decision{DecisionID: created.Decision.DecisionID}, e
	}
	if e = json.Unmarshal(data, &response); e != nil {
		return api.Decision{DecisionID: created.Decision.DecisionID}, e
	}
	if response.Err != nil {
		return api.Decision{DecisionID: created.Decision.DecisionID}, response.Err
	}
	var resolved api.DecisionResult
	e = json.Unmarshal(response.Result, &resolved)
	return resolved.Decision, e
}

// guardStateRoot は、このセッションの guard の記録と作業フォルダの置き場所。default のセッションは
// 状態のフォルダの直下、ほかのセッションはそのセッションのフォルダ（サーバーの guardRoot と同じ。Issue #67）。
// --session が無ければ、ペインの中で渡される IKESU_SOCKET_PATH のセッションを使う。
func (r *runner) guardStateRoot() string {
	session := r.o.Session
	if session == "" {
		if socket := r.o.getenv("IKESU_SOCKET_PATH"); socket != "" {
			if dir := filepath.Dir(socket); filepath.Dir(dir) == api.StateDir() {
				session = filepath.Base(dir)
			}
		}
	}
	if session == "" || session == "default" || !api.ValidSessionName(session) {
		return api.StateDir()
	}
	return api.SessionDir(session)
}

// viaMarker は、guard の目印にあるソケットへ話す runner（サーバーだけ引き継いだ後でも、その
// ペインのサーバーへ届くように）。
func (r *runner) viaMarker(socket string) runner {
	next := *r
	getenv := next.o.getenv
	next.o.Explicit = false
	next.o.Getenv = func(key string) string {
		if key == "IKESU_SOCKET_PATH_EXPLICIT" {
			return "1"
		}
		if key == "IKESU_SOCKET_PATH" {
			return socket
		}
		return getenv(key)
	}
	return next
}
