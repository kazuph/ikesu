package guard

import "strings"

// These helpers inspect syntax and variable attributes using Bash builtins.
// They never evaluate the inspected text or change the caller's IFS/match state.
const bashSimpleForms = `_ikesu_guard_reserved_name() {
 [[ $1 == "${_ikesu_guard_reason_name:-AI_GUARD_REQUEST_REASON}" ]] && return 0
 case "$1" in _ikesu_guard_*|AI_GUARD_*|IKESU_*|BASH_ENV|ZDOTDIR|ENV|PATH|CLAUDE_CODE_SHELL_PREFIX) return 0;; esac
 return 1
}
_ikesu_guard_plain_variable() {
 local _ikesu_guard_name="$1" _ikesu_guard_decl _ikesu_guard_flags
 case "$_ikesu_guard_name" in ''|[!a-zA-Z_]*|*[!a-zA-Z0-9_]*) return 1;; esac
 _ikesu_guard_reserved_name "$_ikesu_guard_name" && return 1
 _ikesu_guard_decl=$(builtin trap - ERR; builtin declare -p "$_ikesu_guard_name" 2>/dev/null) || return 0
 _ikesu_guard_flags="${_ikesu_guard_decl#declare }"
 _ikesu_guard_flags="${_ikesu_guard_flags%% *}"
 [[ -z ${_ikesu_guard_flags//[-rx]/} ]]
}
_ikesu_guard_numeric_form() {
 local _ikesu_guard_expr="$1" _ikesu_guard_name _ikesu_guard_value IFS=' '
 case "$_ikesu_guard_expr" in *'['*|*'$'*|*'` + "`" + `'*|*'"'*|*"'"*|*';'*) return 1;; esac
 _ikesu_guard_expr="${_ikesu_guard_expr//[!a-zA-Z0-9_]/ }"
 for _ikesu_guard_name in $_ikesu_guard_expr; do
  case "$_ikesu_guard_name" in [0-9]*) continue;; esac
  _ikesu_guard_plain_variable "$_ikesu_guard_name" || return 1
  _ikesu_guard_value="${!_ikesu_guard_name-}"
  case "$_ikesu_guard_value" in *[!0-9+-]*) return 1;; esac
 done
 return 0
}
_ikesu_guard_simple_form() {
 local _ikesu_guard_text="$1" _ikesu_guard_char _ikesu_guard_quote='' _ikesu_guard_escape=0
 local _ikesu_guard_token='' _ikesu_guard_name _ikesu_guard_declaration=0 _ikesu_guard_seen=0
 case "$_ikesu_guard_text" in
  '(('*'))') _ikesu_guard_numeric_form "${_ikesu_guard_text:2:${#_ikesu_guard_text}-4}"; return $?;;
 esac
 if [[ $_ikesu_guard_text == '[[ '* && $_ikesu_guard_text == *' ]]' ]]; then
  _ikesu_guard_text="${_ikesu_guard_text:3:${#_ikesu_guard_text}-6}"
  [[ $_ikesu_guard_text == *"${_ikesu_guard_reason_name:-AI_GUARD_REQUEST_REASON}"* ]] && return 1
  case "$_ikesu_guard_text" in *AI_GUARD_*|*IKESU_*|*_ikesu_guard_*|*BASH_ENV*|*ZDOTDIR*|*'${ENV'*|*'${PATH'*|*CLAUDE_CODE_SHELL_PREFIX*|*'['*|*'('*) return 1;; esac
  case " $_ikesu_guard_text " in *' -eq '*|*' -ne '*|*' -gt '*|*' -ge '*|*' -lt '*|*' -le '*)
   case "$_ikesu_guard_text" in *'${'*) return 1;; esac
   # Consume $$ as a pair before checking the character after each remaining $.
   case "${_ikesu_guard_text//\$\$/}" in *'$'[!a-zA-Z_#?\$!]*) return 1;; esac
   _ikesu_guard_text="${_ikesu_guard_text//\$/}"
   _ikesu_guard_text="${_ikesu_guard_text//\"/}"
   _ikesu_guard_text="${_ikesu_guard_text//\'/}"
   _ikesu_guard_numeric_form "$_ikesu_guard_text"; return $?;; esac
  return 0
 fi
 case "$_ikesu_guard_text" in local\ *|declare\ *)
  _ikesu_guard_declaration=1
  _ikesu_guard_text="${_ikesu_guard_text#* }";;
 esac
 # A single command substitution runs in a child shell. Restrict this shortcut
 # to one complete RHS with no nested expansion syntax; DEBUG checks its body.
 _ikesu_guard_name="${_ikesu_guard_text%%=*}"
 if [[ $_ikesu_guard_text == *=* ]]; then
  local _ikesu_guard_rhs="${_ikesu_guard_text#*=}"
  case "$_ikesu_guard_rhs" in
   '$('*')')
    _ikesu_guard_rhs="${_ikesu_guard_rhs:2:${#_ikesu_guard_rhs}-3}"
    case "$_ikesu_guard_rhs" in *'('*|*')'*|*'${'*|*'$['*|*'` + "`" + `'*|*'\'*) ;;
     *) _ikesu_guard_plain_variable "$_ikesu_guard_name"; return $?;;
    esac;;
  esac
 fi
 # Split only at unquoted whitespace. Any unquoted shell operator or unfinished
 # quoting is uncertain and goes to the full parser instead.
 _ikesu_guard_text+=' '
 while [[ -n $_ikesu_guard_text ]]; do
  _ikesu_guard_char="${_ikesu_guard_text:0:1}"
  _ikesu_guard_text="${_ikesu_guard_text:1}"
  if [[ $_ikesu_guard_escape == 1 ]]; then
   _ikesu_guard_token+="$_ikesu_guard_char"; _ikesu_guard_escape=0; continue
  fi
  if [[ $_ikesu_guard_quote != "'" ]]; then
   if [[ $_ikesu_guard_char == '$' ]]; then
    case "$_ikesu_guard_text" in
     '(('*|'['*) return 1;;
     '{'*)
      local _ikesu_guard_parameter="${_ikesu_guard_text#\{}"
      _ikesu_guard_parameter="${_ikesu_guard_parameter%%\}*}"
      case "$_ikesu_guard_parameter" in *'='*|*'['*|*'!'*|*'$'*|*'` + "`" + `'*|*'('*|*'}'*) return 1;; esac;;
    esac
   elif [[ $_ikesu_guard_char == '` + "`" + `' ]]; then return 1; fi
  fi
  if [[ -n $_ikesu_guard_quote ]]; then
   _ikesu_guard_token+="$_ikesu_guard_char"
   if [[ $_ikesu_guard_char == "$_ikesu_guard_quote" ]]; then _ikesu_guard_quote=''
   elif [[ $_ikesu_guard_char == '\' && $_ikesu_guard_quote == '"' ]]; then _ikesu_guard_escape=1; fi
   continue
  fi
  case "$_ikesu_guard_char" in
   '\') _ikesu_guard_escape=1; _ikesu_guard_token+="$_ikesu_guard_char";;
   "'"|'"') _ikesu_guard_quote="$_ikesu_guard_char"; _ikesu_guard_token+="$_ikesu_guard_char";;
   ' '|$'\t'|$'\r'|$'\n')
    [[ -z $_ikesu_guard_token ]] && continue
    if [[ $_ikesu_guard_declaration == 1 && $_ikesu_guard_seen == 0 && $_ikesu_guard_token == -- ]]; then _ikesu_guard_token=''; continue; fi
    _ikesu_guard_name="${_ikesu_guard_token%%=*}"
    _ikesu_guard_name="${_ikesu_guard_name%+}"
    if [[ $_ikesu_guard_token != *=* && $_ikesu_guard_declaration != 1 ]]; then return 1; fi
    _ikesu_guard_plain_variable "$_ikesu_guard_name" || return 1
    _ikesu_guard_seen=1; _ikesu_guard_token='';;
   ';'|'&'|'|'|'<'|'>'|'('|')'|'` + "`" + `') return 1;;
   *) _ikesu_guard_token+="$_ikesu_guard_char";;
  esac
 done
 [[ $_ikesu_guard_seen == 1 && -z $_ikesu_guard_quote && $_ikesu_guard_escape == 0 ]]
}
readonly -f _ikesu_guard_reserved_name _ikesu_guard_plain_variable _ikesu_guard_numeric_form _ikesu_guard_simple_form
`

// plainLineOnlyNames は、行の判定だけが中身や引数まで見る名前。設定の targets に入っていても、
// 行の判定を省く近道には使わない。
//   - 中身を別のプログラムに渡して走らせる前置き（env・command・nice・nohup・time など）。行の判定は
//     中のコマンドで判定するが、実行時の判定は前置き自身しか見ない。
//   - シェルとインタプリタ。行の判定はスクリプトの中身や、引数なしの起動を確かめる。
//   - wide-scan の名前。行の判定は、AI が打った最上位の行でだけ探す範囲を確かめる。
//   - 行の判定の入口（_ikesu_guard_needs_check）がいつも判定へ回す名前。
var plainLineOnlyNames = map[string]bool{}

func init() {
	for _, list := range [][]string{
		strings.Fields("env command builtin exec eval source . nice nohup time timeout stdbuf sudo doas arch chroot setsid ionice xargs find direnv"),
		// The shim does not know whether TF_WORKSPACE was inherited.
		strings.Fields("terraform tofu"),
		strings.Fields("sh bash zsh dash ksh fish python python2 python3 perl ruby node osascript"),
		wideScanAlways, wideScanRecursive,
		strings.Fields("trap unset unsetenv setenv export typeset declare local readonly unfunction functions alias unalias set setopt unsetopt shopt chmod chown chgrp sed truncate mkdir install"),
	} {
		for _, name := range list {
			plainLineOnlyNames[name] = true
		}
	}
}

// plainWrappedNames は、行の判定を省いて実行時の判定（guard exec）だけに任せてよい名前。
// plainLineOnlyNames を外し、名前に使える文字だけの名前に限る。
func (a *Assets) plainWrappedNames() []string {
	var names []string
	for _, name := range a.Config.Commands() {
		if plainLineOnlyNames[name] || name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
			continue
		}
		names = append(names, name)
	}
	return names
}

// plainWrappedPattern は plainWrappedNames を case の型に並べたもの（無ければどれにも合わない型）。
func (a *Assets) plainWrappedPattern() string {
	names := a.plainWrappedNames()
	if len(names) == 0 {
		return "'_ikesu_guard_no plain_'"
	}
	for k, name := range names {
		names[k] = quote(name)
	}
	return strings.Join(names, "|")
}

// plainWrappedCharacters は、行の判定を省いてよい行に使える文字（bash・zsh の [!…] の中身）。
// 展開（$ ~ * ? [ { など）・引用符・リダイレクト・区切り（; & |）・= を含む行は、行の判定へ回す。
// = を外すのは、set -k のとき後ろの NAME=値 が環境変数になるため。リダイレクトを外すのは、
// 行の判定（シェルの出力先で動く）と実行時の判定（リダイレクトの後の出力先で動く）とで、
// 止めた理由の届き先が変わるため。
const plainWrappedCharacters = `a-zA-Z0-9_./:@%+,\ -`

// bashPlainForms は、1行ごとの ikesu の起動を減らす判定の関数。
//
// _ikesu_guard_plain_wrapped: 行が「guard の包み関数の名前 + 文字だけの引数」なら、行の判定を
// 省く（包み関数が guard exec で同じ判定をする）。包み関数は起動ファイルが定義したもので、
// 中身が生成したとおりのときだけ。起動の途中（ユーザーの BASH_ENV を読んでいる間）は省かない。
//
// _ikesu_guard_reads_variables: 行がシェル変数を読みうるか。読まない行には変数の写しを渡さない
// （300個の変数で1行あたり約5ms）。分からないときは読むものとして扱う。
func (a *Assets) bashPlainForms() string {
	return `_ikesu_guard_plain_wrapped() {
 local _ikesu_guard_name="${1%%[ ]*}" _ikesu_guard_body
 [[ ${_ikesu_guard_finalized-} == 1 ]] || return 1
 builtin shopt -q nocasematch && return 1
 case "$1" in *[!` + plainWrappedCharacters + `]*) return 1;; esac
 case "$_ikesu_guard_name" in ` + a.plainWrappedPattern() + `) ;; *) return 1;; esac
 case " ${_ikesu_guard_wrapper_names-} " in *" $_ikesu_guard_name "*) ;; *) return 1;; esac
 _ikesu_guard_body=$(builtin trap - ERR; builtin declare -f -- "$_ikesu_guard_name" 2>/dev/null) || return 1
 [[ $_ikesu_guard_body == "$_ikesu_guard_name () "$'\n'"{ "$'\n'"    _ikesu_guard_forward '$_ikesu_guard_name' \"\$@\" || return \$?"$'\n'"}" ]]
}
_ikesu_guard_reads_variables() {
 local _ikesu_guard_text="${1//>&/>}" _ikesu_guard_first
 case "$_ikesu_guard_text" in *[!a-zA-Z0-9_./:@%+,=\ \'\"\<\>-]*|*'<<'*) return 0;; esac
 _ikesu_guard_first="${_ikesu_guard_text%%[ ]*}"
 case "$_ikesu_guard_first" in ''|*[=\'\"\<\>]*) return 0;; esac
 case "$_ikesu_guard_first" in
 let|declare|typeset|local|readonly|export|unset|cd|pushd|popd|dirs|read|mapfile|readarray|printf|eval|source|.|trap|test|getopts|command|builtin|exec|time|coproc|wait|select|for|case|shift|set|shopt|enable|hash|alias|unalias|type|caller|fc|compgen|complete|compopt|bind|history|pwd|kill|ulimit|umask|jobs|disown) return 0;;
 esac
 return 1
}
readonly -f _ikesu_guard_plain_wrapped _ikesu_guard_reads_variables
`
}

// zshDangerPattern は、行の判定で行全体の確認になる語（小文字）を zsh の型の | でつないだもの。
func (a *Assets) zshDangerPattern() string {
	var words []string
	for _, w := range defaults(a.Config.DangerWords, []string{"publish", "deploy"}) {
		w = strings.ToLower(w)
		if w == "" || strings.Trim(w, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			// 文字と数字だけでない語は、どの行でも近道しない型にする。
			return "*"
		}
		words = append(words, w)
	}
	if len(words) == 0 {
		return "_ikesu_guard_no_word_"
	}
	return strings.Join(words, "|")
}

// zshPlainForms は、bash の _ikesu_guard_plain_wrapped と同じ判断を zsh で行う関数。zsh では
// 関数を読み取り専用にできないので、_ikesu_guard_forward の中身も起動時に写した値と比べる。
func (a *Assets) zshPlainForms() string {
	return `_ikesu_guard_zplain() {
 emulate -L zsh
 local _ikesu_guard_l="${ZSH_DEBUG_CMD-}" _ikesu_guard_n
 [[ $_ikesu_guard_l != *[!` + plainWrappedCharacters + `]* ]] || return 1
 # zsh の行は打った行として判定され、deploy・publish を含む行は行全体で確認になる
 # （danger-word-line）。包み関数の判定はコマンドごとなので、その語を含む行は近道しない。
 [[ ${(L)_ikesu_guard_l} != *(` + a.zshDangerPattern() + `)* ]] || return 1
 _ikesu_guard_n="${_ikesu_guard_l%% *}"
 case "$_ikesu_guard_n" in (` + a.plainWrappedPattern() + `) ;; (*) return 1;; esac
 [[ -n ${_ikesu_guard_zforward-} && ${functions[_ikesu_guard_forward]-} == "${_ikesu_guard_zforward-}" ]] || return 1
 [[ ${functions[$_ikesu_guard_n]-} == $'\t'"_ikesu_guard_forward '$_ikesu_guard_n' \"\$@\" || return \$?" ]]
}
`
}
