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
- `outcome`（asks.jsonl）: `approve`・`day_allow`・`reject`・`expired`・`cancelled`・`l1_allow` に加えて、人に聞かずに止めた `blocked`・`denied`・`no_reason`（申請文なし・日本語でない）・`no_server`（判断待ちのサーバーに接続できない）。`wait_failed` は判断待ちを作った後、返事を待つ間に通信が切れたもの（人の画面に出た可能性があるので `asked_human` は true）。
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
