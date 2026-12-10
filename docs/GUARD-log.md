# ikesu guard の記録と `ikesu guard log`

guard は判定と、人に聞いた結果を2つのファイルに残します。どちらも `<状態フォルダ>/guard/` にあり、権限は 0600、追記はフォルダの排他ロックで1行ずつ行います。上限を超えると1世代だけ `.1` へ回し、読むときは `.1` から古い順に読みます。

| ファイル | 中身 | 回す大きさ |
|---|---|---|
| `decisions.jsonl` | 判定（人に聞くか止める判定、L1 で通したもの、未確定で通したものなど。ふつうに通る行は残しません） | 256MB |
| `asks.jsonl` | 人に聞いた結果と、人に聞かずに止めた結果 | 64MB（1件16KBまで） |

## 主な項目

- `request_reason`: エージェントの申請文（`AI_GUARD_REQUEST_REASON`）。伏せ字処理済みで、環境変数の秘密の値（名前に TOKEN・KEY・SECRET・PASSWORD などを含む8文字以上の値）は `$名前` に置き換えます。申請文は自由な文章なので、決まった形（`KEY=値`・`Authorization: Bearer`・`sk-` など）に合わない秘密は残ることがあります。
- `repo`: cwd を含むリポジトリ。リポジトリの外なら空です（この版からは空でも項目を書きます）。
- `asked_human`（asks.jsonl）: 人に判断待ちを出したか。`false` は、人に聞かずに通した・止めたもの。この版より前の行には項目がありません。
- `outcome`（asks.jsonl）: `approve`・`day_allow`・`reject`・`expired`・`cancelled`・`l1_allow` に加えて、人に聞かずに止めた `blocked`・`denied`・`no_reason`（申請文なし・日本語でない）・`no_server`（判断待ちのサーバーに接続できない）。`wait_failed` は判断待ちを作った後、返事を待つ間に通信が切れたもの（人の画面に出た可能性があるので `asked_human` は true）。`changed_after_approval` は、人が承認したが、承認画面で見せた rm・mv の対象が承認のあとで変わっていた（作り直し・中身の変更・消えた・現れた）ので実行しなかったもの。
- `decision_latency_ms`（asks.jsonl）: 判断待ちが最初に画面に出てから答えるまでの時間。画面に出た記録が無いときは、判断待ちを作ってから答えるまで。`shown_on` は画面に出た送り先。
- `detail`（asks.jsonl）: 止めたときにエージェントへ返した理由の補足。

`blocked`・`denied` は `ikesu guard audit` の束には入れません（`ikesu guard log --stopped` で見ます）。`wait_failed` は人に聞いたものなので `--stopped` には出ず、`--asks` で見ます。`ikesu guard audit` では、サーバーに残った本当の答え（承認・却下・期限切れ）があればそちらで数えます。

## `ikesu guard log`

```
ikesu guard log [--lines N] [--json] [--follow] [--asks | --stopped]
                [--grep TEXT] [--verdict V[,V]] [--repo PATH|NAME] [--agent NAME] [--since 30m|12h|7d|2w|日付|RFC3339|UNIX秒]
```

- 既定は `decisions.jsonl`。`--asks` は `asks.jsonl`、`--stopped` は人に聞かずに止めたものだけ。
- `--grep` はコマンド・申請文・判定理由・規則・回答・補足を、大文字小文字を区別せずに探します。
- `--verdict` は判定（allow・ask・block・deny）、`--asks` のときは `outcome`、`--stopped` のときは止めた4種（blocked・denied・no_reason・no_server）。
- `--verdict` に書けない値はエラーにします。
- `--repo` は `.`・`..`・`/` を含む値ならそのフォルダの下（絶対パスにします）、名前ならそのフォルダ名のリポジトリ。`repo` 項目そのものが無い古い行だけは `cwd` の途中のフォルダ名で見ます。git wt の worktree は worktree のフォルダ名で見ます。
- `--json` は1行1件の JSON をそのまま出します。`--follow` は追記を待って出し続け、ログが回されても新しいファイルを読み続けます。

例:

```
ikesu guard log --stopped --since 1d          # 今日、人に聞かずに止めたもの
ikesu guard log --asks --grep rm --json | jq . # rm を聞いた結果
ikesu guard log --follow --verdict ask,block   # これから出る ask と block を見続ける
```

## rm・mv の承認画面の「実際に起きること」

rm と mv の確認には、申請文の下に、実際に消えるもの・置き換わるものを ikesu が数えて添えます。

- 消えるファイル・フォルダ・シンボリックリンクの数と合計の大きさ。
- git で元に戻せるもの（git に記録した中身から変わっていない）と、戻せないもの（git に無い・コミットしていない変更がある）。git コマンドは動かさず、リポジトリの index を読んで、大きさ・更新時刻・ctime で比べます（リポジトリの設定のフィルターなどを guard の中で動かさないため）。分割 index・sparse index や、ふつうのファイルでない index は読めないので「分からない」と書きます。`.git` も一緒に消すとき（リポジトリごと消すときも）は、git では戻せないと書きます。
- `rm -r link/` のように末尾に / が付いたシンボリックリンクは、リンク先の中身を消すことを注意として書きます。中に別の git リポジトリ（サブモジュールなど）があれば書きます。
- mv の上書き先がもうあれば、置き換わって元の中身が消えることを書きます（`-n` なら移さない、`-b` なら控えを残す）。
- 数えるのは index を読む時間も含めて 300ms・20000 個まで。超えたら「少なくとも」と書いて打ち切ります。読めないフォルダがあったときも「少なくとも」と書きます。確認はいつもどおり出ます。
- 1つの行にほかのコマンドもあるとき（`cd sub && rm x`、`rm a; rm b` など）は、前のコマンドで対象が変わるため数えません。
- 名前に改行などの制御文字があれば、行を偽れないよう引用符で囲んで出します。
- 変数やワイルドカードで名前が確定していない対象は数えません。
- 承認の時に見た対象（コマンドに書かれた名前、mv の移し先）の種類・装置・番号・大きさ・更新時刻を覚え、承認の直後に比べます。変わっていたら実行せず、`changed_after_approval` として記録します。比べるのは名前を挙げた対象そのものだけで、フォルダの奥に後から足されたものは見ません（フォルダの直下が変われば、そのフォルダの更新時刻で分かります）。
