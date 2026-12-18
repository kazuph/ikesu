package guard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kazuph/ikesu/internal/api"
	"mvdan.cc/sh/v3/syntax"
)

// 確認（ask）のティア。L1 は手元だけで済む・判定できないだけのもの、L2 は宛先が
// 開発・検証と分かる外向きのもの、L3 は本番・取り返しがつかない・宛先が分からない・
// guard を変えるもの。決められない ask は L3 に倒す。
const (
	TierL1 = 1
	TierL2 = 2
	TierL3 = 3
)

// 宛先の名前。
const (
	DestProd     = "prod"
	DestDev      = "dev"
	DestEmulator = "emulator"
	DestGitHub   = "github"
	DestHTTP     = "http"
	DestUnknown  = "unknown"
	// DestAWSProfile は、--profile でプロファイルを1つに決めた aws（L2）。
	DestAWSProfile = "aws-profile"
)

// ask の判定へティア・宛先・ティアを決めた規則名を付ける。
func askAt(rule, reason string, tier int, dest string) Verdict {
	return Verdict{Decision: "ask", Rule: rule, Reason: reason, Tier: tier, Dest: dest, TierRule: rule}
}

// effectiveTier は ask のティア（付いていなければ L3）。ask 以外は 0。
func (v Verdict) effectiveTier() int {
	if v.Decision != "ask" {
		return 0
	}
	if v.Tier < TierL1 || v.Tier > TierL3 {
		return TierL3
	}
	return v.Tier
}

func (v Verdict) tierRuleName() string {
	if v.TierRule != "" {
		return v.TierRule
	}
	return v.Rule
}

// tierInfo は1行・1スクリプトの中でいちばん高いティア。
type tierInfo struct {
	tier int
	dest string
	rule string
}

// take は ask のティアが今の最大以上なら置き換える。同じティアでは、宛先が空の
// 判定が、宛先の付いた判定を隠さないようにする。
func (t *tierInfo) take(tier int, dest, rule string) {
	if tier < TierL1 {
		return
	}
	if tier > t.tier || tier == t.tier && (dest != "" || t.dest == "") {
		t.tier, t.dest, t.rule = tier, dest, rule
	}
}

func (t *tierInfo) takeVerdict(v Verdict) {
	if v.Decision == "ask" {
		t.take(v.effectiveTier(), v.Dest, v.tierRuleName())
	}
}

func (t *tierInfo) merge(o tierInfo) { t.take(o.tier, o.dest, o.rule) }

func (v Verdict) withTier(t tierInfo) Verdict {
	if v.Decision == "ask" && t.tier > 0 {
		v.Tier, v.Dest, v.TierRule = t.tier, t.dest, t.rule
	}
	return v
}

// 判定のエラーにティアを持たせる。付いていないエラーは L3。
type tieredError struct {
	err  error
	tier int
}

func (e tieredError) Error() string { return e.err.Error() }
func (e tieredError) Unwrap() error { return e.err }

func lowTierErrorf(format string, args ...any) error {
	return tieredError{fmt.Errorf(format, args...), TierL1}
}
func tierError(err error, tier int) error {
	if err == nil {
		return nil
	}
	return tieredError{err, tier}
}
func errTier(err error) int {
	var t tieredError
	if errors.As(err, &t) {
		return t.tier
	}
	return TierL3
}

// 宛先の決め方: 判定するコマンド自身の引数の値だけを見る。
var destinationFlags = map[string]bool{"--env": true, "-e": true, "--stage": true, "--target": true, "--profile": true}
var developmentNames = map[string]bool{"dev": true, "development": true, "stg": true, "staging": true, "preview": true}

func (i Input) unknownValue(v string) bool {
	return v == unresolvedPlaceholder || i.unknownWords[v]
}

// registryPublishers は、引数に publish（twine は upload）があれば公開のパッケージレジストリへ
// 出すコマンド。公開レジストリへの公開は取り消せない（npm は 72 時間後に unpublish できず、
// crates.io は yank しかできない）ので、--env・-e・--target などの値（npm では npm の設定、
// cargo ではビルド先の三つ組）が dev でも L2 にしない（BUG-3、2026-12-14）。
// npx・bunx などの起動役は、その後ろのコマンドが何でも publish の語で公開と見なす（fail closed）。
var registryPublishers = map[string]string{
	"npm": "publish", "pnpm": "publish", "yarn": "publish", "bun": "publish", "cargo": "publish",
	"lerna": "publish", "changeset": "publish", "vsce": "publish", "ovsx": "publish", "poetry": "publish",
	"uv": "publish", "hatch": "publish", "pdm": "publish", "flit": "publish", "dart": "publish",
	"flutter": "publish", "jsr": "publish", "deno": "publish", "gem": "push", "twine": "upload",
	"npx": "publish", "bunx": "publish", "pnpx": "publish", "uvx": "publish", "pipx": "publish",
}

// registryPublish は、i が公開のパッケージレジストリへの公開か。
func registryPublish(i Input) bool {
	cmd := strings.ToLower(filepath.Base(i.Command))
	word, ok := registryPublishers[cmd]
	if !ok {
		return false
	}
	// npm は一意な前置き（pu・pub・publ…）を publish と読む（npm 11 の lib/utils/cmd-list.js の
	// deref が abbrev で解決する。2026-12-14 レビュー）。npx などの起動役は、npm の後ろだけ読む。
	npm := cmd == "npm"
	for _, a := range i.Args {
		low := strings.ToLower(a)
		if low == word || word != "publish" && low == "publish" || npm && npmPublishAbbrev(low) {
			return true
		}
		if strings.ToLower(filepath.Base(a)) == "npm" {
			npm = true
		}
	}
	return false
}

// npmPublishAbbrev は、npm が publish と読む略記か（2文字以上の publish の前置き）。
func npmPublishAbbrev(a string) bool {
	return len(a) >= 2 && strings.HasPrefix("publish", a)
}

func destinationTier(i Input) (int, string) {
	if registryPublish(i) {
		return TierL3, DestProd
	}
	for _, a := range i.Args {
		if strings.Contains(strings.ToLower(a), "prod") {
			return TierL3, DestProd
		}
	}
	var values []string
	args := i.Args
	for n := 0; n < len(args); n++ {
		name, value, joined := strings.Cut(args[n], "=")
		if !destinationFlags[name] {
			continue
		}
		if !joined {
			if n+1 >= len(args) {
				return TierL3, DestUnknown
			}
			value = args[n+1]
			n++
		}
		if i.unknownValue(value) {
			return TierL3, DestUnknown
		}
		values = append(values, strings.ToLower(value))
	}
	if len(values) == 0 {
		return TierL3, DestUnknown
	}
	for _, v := range values {
		if !developmentNames[v] {
			return TierL3, DestUnknown
		}
	}
	return TierL2, DestDev
}

func destinationAsk(i Input, rule, reason string) Verdict {
	tier, dest := destinationTier(i)
	return askAt(rule, reason, tier, dest)
}

// loopbackURL は localhost・127.0.0.0/8・::1 だけを指す http(s) の URL かどうか。
func loopbackURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback() && !ip.Is4In6()
}

// awsAsk は aws の確認。エミュレーター（L1）と見なすのは、そのコマンドの引数に正確に
// --endpoint-url があり、値が全部ループバックの http(s) URL で、省略形（--endpoint など）が
// 無いときだけ。環境変数 AWS_ENDPOINT_URL は見ない（サービス別の AWS_ENDPOINT_URL_<サービス> が
// 優先され、AWS_IGNORE_CONFIGURED_ENDPOINT_URLS で無視もでき、行の中の unset・export も追えないため）。
// エミュレーターでなく、使うプロファイルが1つに決まると確かめられたときは L2
// （awsSpaceProfile）。任せる（スペース許可。1・3・6・12・24時間）は、そのプロファイルにだけ効く。それ以外は L3。
// どのプロファイルを任せるかは、確認のたびに人が選ぶ。設定ファイルには書かない（会社ごとの
// プロファイル名が、公開した dotfiles などへ入ってしまうため。2026-12-16）。
func awsAsk(i Input) Verdict {
	v := awsEndpointAsk(i)
	if v.effectiveTier() != TierL3 {
		return v
	}
	if !awsNamesProfile(i.Args) && !awsHelpOrVersion(i.Args) {
		return result("deny", "aws-profile-required", awsProfileRequiredReason)
	}
	if profile, ok := awsSpaceProfile(i); ok {
		reason := "AWSコマンドには承認が必要です。プロファイル " + profile + " を指定しているため、このプロファイルに限って任せる（1・3・6・12・24時間から選ぶ）を選べます。"
		return askAt("aws", reason, TierL2, DestAWSProfile).withGrantClass(awsProfileClass(profile))
	}
	return v
}

// awsProfileRequiredReason は、--profile の無い aws を止めるときに AI へ返す文。
const awsProfileRequiredReason = "aws コマンドには --profile <プロファイル名> を付けてください。既定のプロファイルを使うときも --profile default と書きます。--profile の無い aws は、承認を出さずに止めます。"

// awsNamesProfile は、aws の引数に --profile NAME か --profile=NAME（NAME は空でない）があるか。
// どのアカウントを触るかをコマンドの上に書かせるため、--profile の無い aws は聞かずに止める
// （2026-12-18 ユーザーの決定）。省略形（--prof など）や AWS_PROFILE は数えない。
// 1つに決まるか・値が確定しているかは、ここでは見ない（L2 にできるかは awsSpaceProfile が決める）。
func awsNamesProfile(args []string) bool {
	for n, arg := range args {
		if arg == "--profile" && n+1 < len(args) && args[n+1] != "" {
			return true
		}
		if value, ok := strings.CutPrefix(arg, "--profile="); ok && value != "" {
			return true
		}
	}
	return false
}

// awsHelpOrVersion は、アカウントに触らない aws --version と aws ... help か。
// これらは --profile が無くても止めない（今までどおり聞く）。
func awsHelpOrVersion(args []string) bool {
	return len(args) > 0 && (args[len(args)-1] == "help" || slices.Equal(args, []string{"--version"}))
}

func awsEndpointAsk(i Input) Verdict {
	const reason = "AWSコマンドには承認が必要です。"
	const flag = "--endpoint-url"
	var endpoints []string
	args := i.Args
	for n := 0; n < len(args); n++ {
		name, value, joined := strings.Cut(args[n], "=")
		if len(name) >= 3 && name != flag && strings.HasPrefix(flag, name) && strings.HasPrefix(name, "--e") {
			return askAt("aws", reason, TierL3, DestUnknown)
		}
		if name != flag {
			continue
		}
		if !joined {
			if n+1 >= len(args) {
				return askAt("aws", reason, TierL3, DestUnknown)
			}
			value = args[n+1]
			n++
		}
		endpoints = append(endpoints, value)
	}
	if len(endpoints) == 0 {
		return askAt("aws", reason, TierL3, DestUnknown)
	}
	for _, e := range endpoints {
		if i.unknownValue(e) || !loopbackURL(e) {
			return askAt("aws", reason, TierL3, DestUnknown)
		}
	}
	return askAt("aws", reason, TierL1, DestEmulator)
}

// スペース許可の class は、プロファイルごとに分ける（あるプロファイルの許可で、別のプロファイルを通さない）。
const awsProfileClassPrefix = "aws-profile."

// awsProfileHashedClassPrefix は、そのままでは class に使えない名前（大文字・記号・長い名前）の
// class の前置き。awsProfileClassPrefix と1文字目から違うので、そのまま使う名前と重ならない。
const awsProfileHashedClassPrefix = "aws-profile-h."

// awsProfileClass は、プロファイルのスペース許可の class。名前がそのまま class に使えればそれを、
// 使えなければ名前の SHA-256 の先頭16バイト（16進32文字）を使う。大文字小文字は区別する
// （aws もプロファイル名の大文字小文字を区別する）。
func awsProfileClass(profile string) string {
	if class := awsProfileClassPrefix + profile; api.GuardGrantClass(class) {
		return class
	}
	sum := sha256.Sum256([]byte(profile))
	return awsProfileHashedClassPrefix + hex.EncodeToString(sum[:16])
}

// awsProfileEnv は、プロファイルの定義の場所・使うプロファイル・使う鍵・宛先を変える環境変数。
// どれかが空でない値で入っていれば、--profile の名前だけでは使う権限が決まらない（L3 のまま）。
// HOME は ~/.aws/config・~/.aws/credentials の場所を決める。AWS_ENDPOINT_URL_<サービス> も見る。
var awsProfileEnv = []string{
	"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_ENDPOINT_URL",
}

func awsProfileEnvName(name string) bool {
	return slices.Contains(awsProfileEnv, name) || strings.HasPrefix(name, "AWS_ENDPOINT_URL_") || name == "HOME"
}

// awsSpaceProfile は、aws のコマンドが使うプロファイルが1つに決まると確かめられたとき、
// その名前を返す。次を全部満たすときだけ。決められないときは false（L3 のまま）。
//   - そのコマンド自身の引数に --profile NAME か --profile=NAME がちょうど1つある。--profile の
//     省略形（--prof など。aws は argparse の前置きの省略を受け付ける）は1つも無い。値は確定している。
//   - --endpoint-url もその省略形も無い。サブコマンド configure（プロファイルを書き換えられる）でない。
//   - 消す・止める操作（awsIrreversible）でない。戻せない操作は、任せたプロファイルでも毎回聞く。
//   - 引数・前置きの代入に未確定のものが無い。
//   - プロファイルの定義の場所・使うプロファイル・鍵を変える環境変数（awsProfileEnv・HOME）が、
//     コマンドの環境に空でない値で入っていない。行の中でそれを変えうる形（代入・export・source・eval・
//     関数・cd など）も無い（awsEnvUncertain）。
func awsSpaceProfile(i Input) (string, bool) {
	if i.Unresolved || i.UnresolvedArg || i.awsEnvUncertain {
		return "", false
	}
	const flag = "--profile"
	const endpoint = "--endpoint-url"
	profile, found := "", false
	args := i.Args
	for n := 0; n < len(args); n++ {
		name, value, joined := strings.Cut(args[n], "=")
		if i.unknownValue(args[n]) || strings.EqualFold(args[n], "configure") {
			return "", false
		}
		if strings.HasPrefix(name, "--") && (name != flag && strings.HasPrefix(flag, name) || strings.HasPrefix(endpoint, name)) {
			return "", false
		}
		if name != flag {
			if awsIrreversible(args[n]) {
				return "", false
			}
			continue
		}
		if found {
			return "", false
		}
		if !joined {
			if n+1 >= len(args) {
				return "", false
			}
			n++
			value = args[n]
		}
		if i.unknownValue(value) {
			return "", false
		}
		profile, found = value, true
	}
	if !found || profile == "" {
		return "", false
	}
	for name, value := range i.Env {
		if value != "" && awsProfileEnvName(name) && name != "HOME" {
			return "", false
		}
	}
	return profile, true
}

// awsIrreversibleOps は、戻せない aws の操作名の前置き（delete-table・terminate-instances など）。
var awsIrreversibleOps = []string{"delete", "terminate", "remove", "purge", "deregister", "destroy"}

// awsIrreversible は、aws の引数が戻せない操作に見えるか。操作名の前置き（awsIrreversibleOps）・
// s3 の rm・rb・mv（mv は元を消す）・sync などの --delete。値の中の語（テーブル名 delete-me など）
// でも当たるが、そのときは毎回聞く側に倒す。
func awsIrreversible(arg string) bool {
	lower := strings.ToLower(arg)
	if lower == "rm" || lower == "rb" || lower == "mv" || lower == "--delete" {
		return true
	}
	if strings.HasPrefix(lower, "-") {
		return false
	}
	for _, op := range awsIrreversibleOps {
		if strings.HasPrefix(lower, op) {
			return true
		}
	}
	return false
}

// awsEnvChangingCommands は、今のシェルの変数・環境を変えうる組み込みと、中身を読まずに
// コードを走らせる組み込み。cd・pushd・popd は zsh の chpwd などのフック（direnv など）で
// 環境を変えうる。
var awsEnvChangingCommands = map[string]bool{
	"eval": true, "source": true, ".": true, "export": true, "declare": true, "typeset": true,
	"local": true, "readonly": true, "integer": true, "float": true, "unset": true, "setenv": true,
	"unsetenv": true, "read": true, "readarray": true, "mapfile": true, "vared": true, "getopts": true,
	"printf": true, "print": true, "let": true, "zparseopts": true, "alias": true, "unalias": true,
	"functions": true, "unfunction": true, "autoload": true, "enable": true, "emulate": true,
	"trap": true, "cd": true, "pushd": true, "popd": true, "chdir": true,
}

// lineMayChangeAWSEnv は、行（またはスクリプト）の中に、aws が使うプロファイルの定義の場所・
// 使うプロファイル・鍵（awsProfileEnvName）を変えうる形があるか。前置きの代入
// （AWS_PROFILE=x aws ...）・文としての代入・export などの宣言・${X:=...}・算術・関数の定義と
// 呼び出し・eval・source・cd などを、分からなければ変えうると見なす（fail closed）。
// その行の aws だけを L2 にする判定（awsSpaceProfile）にだけ使う。
func lineMayChangeAWSEnv(i Input, tree *syntax.File) bool {
	found := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if found {
			return false
		}
		switch n := node.(type) {
		case *syntax.Assign:
			if n.Name != nil && awsProfileEnvName(n.Name.Value) {
				found = true
			}
		case *syntax.DeclClause:
			for _, a := range n.Args {
				if a.Name == nil && a.Value != nil {
					// export "$X"=... のような、名前を実行時に決める形。オプションだけは見逃す。
					if word, ok := claudeLiteral(a.Value); !ok || !strings.HasPrefix(word, "-") {
						found = true
					}
				}
			}
		case *syntax.ParamExp:
			if n.Exp != nil && n.Param != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull) && awsProfileEnvName(n.Param.Value) {
				found = true
			}
		case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause, *syntax.FuncDecl, *syntax.CoprocClause:
			found = true
		case *syntax.CallExpr:
			found = callMayChangeAWSEnv(i, n)
		}
		return !found
	})
	return found
}

func callMayChangeAWSEnv(i Input, call *syntax.CallExpr) bool {
	words := call.Args
	for len(words) > 0 {
		name, ok := claudeLiteral(words[0])
		if !ok {
			return true
		}
		if name == "builtin" || name == "command" {
			words = words[1:]
			continue
		}
		return awsEnvChangingCommands[name] || i.shellFunctions[name]
	}
	return false
}
