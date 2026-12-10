# guard の箱（sandbox）の試作

2026-12-10 の試作。確認（ask）を減らすために、コマンドの文字列を読んで判断する代わりに、
OS に「作業ツリーの外への書き込み」と「外への通信」だけを止めさせる箱を作り、
これまでの確認の記録からどれだけ減らせたかを見積もる。

## 箱の中で走らせる

```
ikesu guard sandbox [--write DIR]... [--net] [--port N]... -- <cmd> [args...]
```

- 書き込んでよい場所（既定）: 作業ツリー（cwd を含む git の作業ツリーの一番上。無ければ cwd）、
  git worktree で作った作業ツリーなら、その .git と共有の .git（.git のファイルが git の作ったとおりの
  形のときだけ。箱の中から .git を書き換えて次の箱を広げられないように）、`/tmp`（macOS ではユーザーの
  一時フォルダも）、go build のキャッシュ。一時フォルダとキャッシュは TMPDIR などの環境変数では広がらない。
  `--write` で足せる（無いフォルダはエラー）。
- 読むこと、すでに開いている標準出力などへの書き込み、端末（`/dev/tty`・`/dev/pts`・`/dev/ptmx`）、
  `/dev/null`・`/dev/shm` は止めない。端末への入力の差し込み（TIOCSTI）は止める。
- 外への通信: 既定で止める。`--net` で止めない。
  - Linux は Landlock で TCP の接続を止め（ローカルも含む。手元のサーバーへつなぐときは `--port N`）、
    seccomp で TCP と unix 以外のソケット（UDP・MPTCP・raw など）と io_uring を作らせない。
    空いている番号（ポート 0）での待ち受けはできる。カーネル 6.7 以上（Landlock の版 4）が要る。
    版 6 以上なら、箱の外の abstract の unix ソケットへの接続と、箱の外のプロセスへのシグナルも止める。
  - macOS は Seatbelt（`/usr/bin/sandbox-exec`）。unix のソケットと localhost への通信は通す。
    作業ツリーの中でも、.git の `hooks`・`config`・`config.worktree` は書かせず、.git そのものの名前を変えたり
    置き換えたりさせない（箱の外で走る git に仕掛けを残せるため）。
- Linux は Landlock の版 3（カーネル 6.2）より前では走らせない（外のファイルを truncate で空にできるため）。
- 箱の中では setuid の命令（sudo など）は動かない（PR_SET_NO_NEW_PRIVS）。
- 見つからないコマンドは 127、走らせられないときは 126 で終わる。
- guard は箱の中のコマンドも箱の外と同じく判定する（`ikesu guard sandbox -- git push -f` は git push -f
  として止まる）。箱を広げる `--net`・`--write`・`--port` を付けたものは確認になる（規則 sandbox-widen）。

## 見積もり

```
ikesu guard audit --sandbox [--since 30d] [--json] [--top N]
```

asks.jsonl の確認を、箱の中ならどうなるかで分ける。

| 分類 | 箱の中では |
| --- | --- |
| 作業ツリーの中だけ（rm・mv の行き先とリダイレクト先がみな作業ツリーか /tmp の中、作業ツリーの中の git reset・stash drop・commit --amend） | 聞かずに通せる |
| 中身を読めない（unresolved 系。スクリプトや展開で行き先がわからない行。リポジトリの中で走ったもの） | 聞かずに通せる（箱を越えたらそこで止まる） |
| 外への通信（push・http の書き込み・本番の宛先、curl・ssh・npm install などを含む行） | 今までどおり聞く |
| 作業ツリーの外を書く（`~`・HOME・`/` で始まる展開・`..` で外へ出る行き先、cd・git -C・GIT_DIR で別の場所で動く行、リポジトリの外で走った行） | 今までどおり聞く |
| そのほか（rm・mv の行に、書き込むかわからない別のコマンドがあるものなど） | 今までどおり聞く |

迷うものは「今までどおり聞く」側に数える（見積もりを楽観にしないため）。
記録の文字列からの見積もりなので目安。人に判断待ちを出した件数（`asked_human`）と、
そのうち箱で減らせた件数も別に出す。

## 既知の制限

- Linux（Landlock）は「許す場所」しか書けないので、作業ツリーの中の .git の hooks と config を守れない。
  箱の中で .git/hooks を書き換えると、箱の外で git を走らせたときに走る。
- Linux では、外のファイルの中身は変えられないが、chmod・chown・時刻・xattr は変えられる（Landlock の範囲外）。
- パス名の unix ソケット（docker.sock、ikesu のサーバーのソケットなど）へはつなげる（両 OS）。そこから
  箱の外で命令を走らせられるものがある。
- go build のキャッシュと /tmp は箱の外とも共有なので、書き換えて箱の外の実行に影響を残せる。
- macOS では config を守るため、config を書く git（`git remote add`・`git branch -d` など）は箱の中で失敗する。
  サブモジュールの .git/modules の中は守っていない。`(allow default)` なので、osascript などほかのアプリを
  動かす道と、DNS の問い合わせは止まらない。
- macOS の動きは Linux の CI では確かめていない（決まりの文章の試験だけ）。
