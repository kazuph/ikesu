package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/guard"
	"github.com/kazuph/ikesu/internal/platform"
	"os"
	"slices"
	"strings"
	"time"
)

// Only the app loop reads/writes this state. It is not loaded from shell
// variables or guard files that the script could replace.
type guardExecutionBinding struct {
	Owner        int
	ProcessStart string
	Pane         string
	Claims       []api.GuardExecutionClaim
	// 行の承認（規則名 line-approved）の claim だけが使う。承認された時刻。
	ApprovedAt time.Time
	// この判断待ちの「1日許可」でサーバーが新しく書いた許可（承認を無効にするとき消す）。
	DayRoot, DayCwd string
}

// 行の承認の claim が有効な長さ。
const guardLineApprovalTTL = 10 * time.Minute

// guardProcArgs はカーネルから argv を読む。試験で差し替える。
var guardProcArgs = platform.ProcArgs

// 行の判定を呼ぶ guard line の --via の種類。1段目の確認を出す側で、持ち主は guard の親（シェル）。
var guardLineVia = map[string]bool{"accept-line": true, "exec-string": true, "zsh-debug": true, "bash-debug": true}

func guardLineViaOf(argv []string) (string, bool) {
	if len(argv) < 3 || argv[1] != "guard" || argv[2] != "line" {
		return "", false
	}
	for n := 3; n+1 < len(argv); n++ {
		if argv[n] == "--" {
			break
		}
		if argv[n] == "--via" {
			return argv[n+1], guardLineVia[argv[n+1]]
		}
	}
	return "", false
}

// guardArgv は、先頭の --session <名前> を除いた argv（[実行ファイル, guard, 種類, ...]）。
func guardArgv(argv []string) []string {
	if len(argv) >= 3 && argv[1] == "--session" {
		return append([]string{argv[0]}, argv[3:]...)
	}
	if len(argv) >= 2 && strings.HasPrefix(argv[1], "--session=") {
		return append([]string{argv[0]}, argv[2:]...)
	}
	return argv
}

func validClaimHash(hash string) bool {
	decoded, err := hex.DecodeString(hash)
	return err == nil && len(decoded) == sha256.Size
}

func (s *Server) storeGuardExecution(id string, binding guardExecutionBinding) {
	if binding.Owner <= 1 {
		return
	}
	if s.decisions.guardBindings == nil {
		s.decisions.guardBindings = map[string]guardExecutionBinding{}
	}
	s.decisions.guardBindings[id] = binding
}

// guardEntryArgv は、peer がこの ikesu 自身の guard の入口（exec・line・claude-prefix）なら、その
// argv。違えば nil。実行ファイルと argv はカーネルから読む。
func guardEntryArgv(peer int) []string {
	if peer <= 1 {
		return nil
	}
	executable, err := guard.ApprovalExecutable(peer)
	if err != nil {
		return nil
	}
	actual, err := os.Stat(executable)
	if err != nil {
		return nil
	}
	ownPath, err := os.Executable()
	if err != nil {
		return nil
	}
	own, err := os.Stat(ownPath)
	if err != nil || !os.SameFile(actual, own) {
		return nil
	}
	argv := guardArgv(guardProcArgs(peer))
	if len(argv) < 3 || argv[1] != "guard" || (argv[2] != "claude-prefix" && argv[2] != "line" && argv[2] != "exec") {
		return nil
	}
	return argv
}

func guardExecutionOrigin(peer int, params api.DecisionCreateParams) guardExecutionBinding {
	// claim の無い確認も束にする（承認のあとで中身が変わったとき、その確認の「1日許可」で
	// サーバーが書いた許可を消せるように）。claim が無い束は、何も通さない。
	if peer <= 1 || params.Kind != "command_guard" || params.Origin == nil {
		return guardExecutionBinding{}
	}
	var claims []api.GuardExecutionClaim
	if params.GuardExecution != nil {
		if !validClaimHash(params.GuardExecution.CommandHash) {
			return guardExecutionBinding{}
		}
		claims = append(claims, *params.GuardExecution)
	}
	for _, claim := range params.GuardExecutions {
		if len(claims) >= api.GuardLineApprovalLimit {
			break
		}
		if claim.Rule != api.GuardLineApprovedRule || !validClaimHash(claim.CommandHash) {
			return guardExecutionBinding{}
		}
		claims = append(claims, claim)
	}
	// A raw decision.create request cannot supply a binding. The kernel peer
	// must be this actual CLI binary running a guard entry point.
	argv := guardEntryArgv(peer)
	if argv == nil {
		return guardExecutionBinding{}
	}
	parent, identity, err := guard.ApprovalProcess(peer)
	if err != nil {
		return guardExecutionBinding{}
	}
	owner := peer
	if _, ok := guardLineViaOf(argv); ok {
		// 行の判定は短い子プロセスなので、持ち主は親のシェルにする。
		parentParent, parentStart, err := guard.ApprovalProcess(parent)
		if err != nil || parent <= 1 || parentStart == "" || parentParent < 1 || !guardStartBefore(parentStart, identity) {
			return guardExecutionBinding{}
		}
		again, _, err := guard.ApprovalProcess(peer)
		if err != nil || again != parent {
			return guardExecutionBinding{}
		}
		owner, identity = parent, parentStart
	}
	return guardExecutionBinding{Owner: owner, ProcessStart: identity, Pane: params.Origin.PaneID, Claims: claims}
}

// guardAncestors は、peer とその祖先のプロセスの開始時刻。
func guardAncestors(peer int) map[int]string {
	ancestors := map[int]string{}
	seen := map[int]bool{}
	for pid := peer; pid > 1 && !seen[pid]; {
		seen[pid] = true
		parent, identity, err := guard.ApprovalProcess(pid)
		if err != nil {
			break
		}
		ancestors[pid] = identity
		pid = parent
	}
	return ancestors
}

func (s *Server) guardExecutionApproved(peer int, params api.GuardApprovedParams) bool {
	s.pruneGuardExecutions()
	ancestors := guardAncestors(peer)
	store, err := s.db()
	if err != nil {
		return false
	}
	for id, binding := range s.decisions.guardBindings {
		if ancestors[binding.Owner] != binding.ProcessStart || params.PaneID != binding.Pane || !binding.hasClaim(params.GuardExecutionClaim) {
			continue
		}
		// 行の承認は、承認から10分で切れる。
		if params.Rule == api.GuardLineApprovedRule && (binding.ApprovedAt.IsZero() || time.Since(binding.ApprovedAt) > guardLineApprovalTTL) {
			continue
		}
		decision, err := store.Decision(id)
		if err == nil && decision.IsApproval() && (decision.GuardSpace == nil || !decision.GuardSpace.Revoked) {
			return true
		}
	}
	return false
}

func (b guardExecutionBinding) hasClaim(claim api.GuardExecutionClaim) bool {
	for _, c := range b.Claims {
		if c == claim {
			return true
		}
	}
	return false
}

// 承認された判断待ちの行の claim に、承認の時刻を入れる。
func (s *Server) markGuardLineApproved(d api.Decision, now time.Time) {
	binding, ok := s.decisions.guardBindings[d.DecisionID]
	if !ok || !d.IsApproval() {
		return
	}
	if binding.ApprovedAt.IsZero() {
		binding.ApprovedAt = now
		s.decisions.guardBindings[d.DecisionID] = binding
	}
}

// 対話のシェルで次の行が来たとき、そのシェルが持ち主の行の承認を消す。
func (s *Server) clearGuardLineBindings(owner int) {
	for id, binding := range s.decisions.guardBindings {
		if binding.Owner == owner {
			delete(s.decisions.guardBindings, id)
		}
	}
}

func (s *Server) pruneGuardExecutions() {
	for id, binding := range s.decisions.guardBindings {
		_, identity, err := guard.ApprovalProcess(binding.Owner)
		if err != nil || identity != binding.ProcessStart {
			delete(s.decisions.guardBindings, id)
		}
	}
}

// noteGuardDayApproval は、判断待ちの「1日許可」でサーバーが新しく書いた許可を覚える。
func (s *Server) noteGuardDayApproval(id, root, cwd string, added bool) {
	binding, ok := s.decisions.guardBindings[id]
	if !ok || !added {
		return
	}
	binding.DayRoot, binding.DayCwd = root, cwd
	s.decisions.guardBindings[id] = binding
}

// revokeGuardExecution は、承認のあとで中身が変わった判断待ちの承認を無効にする。同じ claim の
// コマンドをもう一度打っても通さず、改めて確認を出すため。消せるのは、その判断待ちを出した
// guard の持ち主（またはその子孫）だけ。この判断待ちで新しく書いた1日許可も消す。
func (s *Server) revokeGuardExecution(peer int, params api.GuardRevokeParams) bool {
	binding, bound := s.decisions.guardBindings[params.DecisionID]
	store, err := s.db()
	if err != nil {
		return false
	}
	d, err := store.Decision(params.DecisionID)
	if err != nil || !d.IsApproval() {
		return false
	}
	// The durable metadata lets the original guard invalidate a space
	// grant even after a live handoff has replaced in-memory bindings.
	if !bound && d.GuardSpace != nil && d.Origin != nil {
		binding = guardExecutionBinding{Owner: d.GuardSpace.Owner, ProcessStart: d.GuardSpace.ProcessStart, Pane: d.Origin.PaneID}
	}
	if binding.Owner <= 1 || binding.Pane != "" && params.PaneID != binding.Pane ||
		guardAncestors(peer)[binding.Owner] != binding.ProcessStart {
		return false
	}
	delete(s.decisions.guardBindings, params.DecisionID)
	if d.GuardSpace != nil && api.GuardSpaceDuration(*d.Answer.OptionID) > 0 {
		recordErr := store.RevokeGuardSpaceDecision(params.DecisionID)
		match := func(g storedSpaceGrant) bool { return g.DecisionID == params.DecisionID }
		if _, err := s.dropGuardGrants(match); err != nil {
			s.spaceGrants = slices.DeleteFunc(s.spaceGrants, match)
			fmt.Fprintln(os.Stderr, "ikesu guard space approval revoke:", err)
			if recordErr != nil {
				fmt.Fprintln(os.Stderr, "ikesu guard space decision revoke:", recordErr)
				return false
			}
		}
	}
	if binding.DayRoot != "" {
		if err := guard.RevokeDayApproval(binding.DayRoot, binding.DayCwd); err != nil {
			fmt.Fprintln(os.Stderr, "ikesu guard day approval revoke:", err)
			return false
		}
	}
	return true
}
