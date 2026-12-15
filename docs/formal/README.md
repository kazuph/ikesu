# 形式検証（TLA+）

ikesu の中で、順番やタイミングで壊れやすい部分を TLA+ で書き、TLC で全部の状態を調べる。

```
scripts/tlc.sh                 # docs/formal の全ての .cfg を調べる
scripts/tlc.sh docs/formal/relay-slots/new-two-phones.cfg
```

- `scripts/tlc.sh` は tla2tools 1.7.4 を取得し、sha256 を確かめてから使う。Java 11 以上が必要。
- 各 `.cfg` の `\* Expected:` の行に、期待する結果（`no error` か `<性質の名前> is VIOLATED`）を書く。TLC の結果がこの行と違うと失敗する。破れた性質の名前も一致しなければならない。直して違反が消えたら、`.cfg` の期待も直す。
- 1つのフォルダに `.tla` は1つ。直す前のコードと直した後の振る舞いは、定数（`Fix...` など）で切り替える。
- live-handoff・endpoint-supervisor・mail-delivery・job-lifecycle の `current-*`（と mail-delivery の `b*`・`handoff-lost-transferred`）は、2026-12-14 の修正の前のコードを表す。修正の後も、既知の違反の参照（性質が空振りしていないことの確認）として残す。各節の「今のコードに当たる設定」に、修正の後のコードを表す `.cfg` を書く。
- 各フォルダには、違反を期待する `.cfg`（既知の不具合）を少なくとも1つ置く。性質が空振りしていないことの確認になる。
- CI（`.github/workflows/ci.yml` の `formal`）が毎回これを動かす。

## relay-slots: 中継の枠（MAX_APPS=4）

`apps/relay/src/room.js` の1部屋に入れるアプリ接続の枠と、bridge が同じ端末の古い接続を切る処理（`internal/bridge/android`）を表す。

| 設定 | 何を表すか | 結果 |
|---|---|---|
| `old-one-phone.cfg` | PR #286 より前。スマホ1台がつなぎ直しを繰り返す | 違反（13手）。2026-12-04 朝の 429 と同じ |
| `new-two-phones.cfg` | PR #286 の後。スマホ2台 | 違反なし（約31万状態） |
| `new-four-phones.cfg` | PR #286 の後。スマホ4台（= MAX_APPS） | 違反（v0.4.292 で直した。直す前の記録として残す） |
| `replace-four-phones.cfg` | v0.4.292 の後。枠が埋まっていても、同じ端末の新しい接続は古い接続を切って入る。スマホ4台 | 違反なし（約51万状態） |

`new-four-phones` の違反: 1台の唯一の接続が「半開き」（スマホは回線が切れて忘れたが、中継はまだ持っている）になると、その接続より新しい同じ端末の接続がないので、bridge はそれを古い接続として切れない。残りの3台が枠を埋めていると、その1台はつなぎ直せない。モデルは Cloudflare 側の接続のタイムアウトを含まないため、実際にはタイムアウトで閉じるまでの間の締め出しになる。v0.4.292 で、枠が埋まっていても、同じ端末からの新しい接続なら、その端末の古い接続を中継が切って受け入れるようにした（`ReplaceSame`、`ConnectReplace`）。ping で生きているかを見る案は、Cloudflare がアプリの ping に自動で答えて中継のコードから見えないため、アプリの変更が要るので採らなかった。直ったのはスマホが4台以下の場合。5台以上だと、戻ってこない端末の半開きの接続が枠を占めて、ほかの端末が断られる状態は残る（枠の数の制限）。

`NoStableLockout` は「接続を持たない端末があり、枠が埋まっていて、bridge にも中継にも枠を空ける手がない」状態が起きないことを表す。`replace-four-phones` ではあわせて `SlotBound`（中継が数える接続は MaxApps 本を超えない）も確かめる。

## live-handoff: 2相の受け渡し（`server live-handoff`）

`internal/server/handoff.go` の `liveHandoff`・`transferHandoff`（引き渡す側の古いサーバー）と、`restoreLive`・`server.go:743-797`（受け取る側の新しいサーバー）を表す。制御用のソケットは2本の FIFO の列にした。時間は2つの期限の印だけで表す。古いサーバーの30秒（`handoff.go:223`）と、新しいサーバーの30秒（`handoff.go:108`）。新しいサーバーは後から起動するので、その期限は古いサーバーの期限より後にしか来ない。Go の読み取りは、期限が過ぎるとデータが届いていても失敗するので、期限の後はどの受信も失敗しうる。

| 設定 | 何を表すか | 結果 |
|---|---|---|
| `current-holds.cfg` | 修正前のコードで成り立っていた性質: PTY を読むのは常に1つ、巻き戻した後は元どおり、古い側が退いたなら新しい側は生きている。活性（受け渡しは終わる・最後は片方だけが接続を受ける）も確かめる | 違反なし（371状態） |
| `current-rollback-output.cfg` | BUG-S7。新しい側は commit を受けた時点で PTY を読み始める（`handoff.go:481`）。古い側が running を待つ間に期限が切れると、新しい側を止めて巻き戻す。その間に新しい側が読んだ出力は消える | 違反（`RollbackKeepsOutput`） |
| `current-two-acceptors.cfg` | 監査の一覧にない。新しい側が自分の期限を過ぎて running を送れないと、アプリのループを止めた後も `apiLoop` まで進んで接続を受け始める（`server.go:782-785`→`:824`）。同じ時に古い側は期限切れで listener を開き直していて（`handoff.go:396`）、まだ新しい側を止めていない（`:335-340`）。数ミリ秒の窓 | 違反（`AtMostOneAcceptor`） |
| `current-pending-input.cfg` | 監査の一覧にない。running が期限の直前に届くと、続けて送る PendingInputs（受け付けたがまだ書いていない入力、`handoff.go:409`）が期限の後になり、書き込みが失敗する。失敗は無視され、新しい側はその入力なしで続ける（`server.go:787-792`） | 違反（`PendingInputsHandedOver`） |
| `current-ok-reply.cfg` | BUG-S6b。古い側はアプリのループを退いた後、API の応答を最大500ミリ秒だけ待って終わる（`server.go:870-876`）。受け渡しの処理はまだ `flushClosedClients`（`handoff.go:230`）の中にいることがある。受け渡しは成功したのに、呼んだ側には失敗に見える（`ikesu upgrade` は残りの session を止める） | 違反（`OkReplyDelivered`） |
| `fixed.cfg` | 直した後の振る舞い（今のコード）: running を送れなければ新しい側は終わる。新しい側は古い側が running を受け取った後（final か EOF）に PTY を読み始める。古い側は final を送る前に期限を外す。古い側は ok を書いてから終わる。全部の不変条件と活性 | 違反なし（337状態） |

今のコードに当たる設定: `fixed.cfg`。4つの定数はすべてコードに入った（`FixChildExitOnRunningFail`・`FixPumpAfterFinal` は 6454bd64、`FixFinalDeadline` は 190c2696、`FixExitWaitsReply` は 3f27d907）。`current-*` は修正前のコードの記録で、行番号も修正前のもの。

- 活性は `WF` を、古い側・新しい側の処理と期限の両方に仮定する（時間は進む）。どちらの cfg でも成り立つ。
- ledger の書き込みを待つところには、修正前は自分の期限がなく、CLI も live-handoff の要求に期限を付けなかった。104eca69 で、待ちは30秒（`handoffLedgerWait`）、CLI の要求は3分で打ち切るようにした。モデルではこの待ちを1回に限り、ledger が空くことに `WF` を仮定した（期限での失敗は巻き戻しの1つとして扱う）。
- final の送信に失敗した時、古い側は入力に加えてメールの受け渡し（ack していない書込）も取り消して自分で ack する（8fed52be）。モデルは final の失敗を巻き戻しの1手として扱い、メールの中身は mail-delivery で扱う。
- 片方が旧版の受け渡し（版上げの最初と戻し）はモデルの外。旧版との往復の e2e（`tests/e2e/handoff_baseline_test.go`、タグ `handoff_baseline`）は手で流すもので、CI では走らない。
- 省いたもの: 状態の中身、guard の付け直しと戻し（`RestoreGuardState`）、mail の ack の柵（`handoff.go:261-265`）、job の監視の止めと再開、表示 client への restart の送信、プロセスの突然の停止（commit の後に新しい側が落ちると誰も受けない。これは扱っていない）。PTY の読み手は全部のペインをまとめて1つにした。

## endpoint-supervisor: 表示 client の再接続

`internal/client/machine_connections.go` の1つの接続先について、`start`（試行の番号 `attempt` を上げて worker を起動）、worker の `post`（`m.events` はバッファなし。context が取り消されても送れることがある）、main loop の処理、`fail`、`retry.due` による再接続、接続ごとの書き手（`machine_writer.go`）を表す。サーバーは接続ごとに順に読むが、2本の接続の間の順序は決めない。

| 設定 | 何を表すか | 結果 |
|---|---|---|
| `current-holds.cfg` | 修正前のコードで成り立っていた性質: 使っている接続は今の試行のもの、入力は1回までしか届かない。活性（いずれつながるか、試行を使い切る）も確かめる | 違反なし（21,146状態） |
| `current-stale-event.cfg` | BUG-C1。`fail()` は context を取り消すが `attempt` を上げない。閉じた接続の EOF が番号の照合（`:178`）を通って処理される | 違反（`NoStaleEvent`、7手） |
| `current-double-backoff.cfg` | BUG-C1 の見え方。その EOF で `retry.failed` がもう一度呼ばれ、1回の切断で待ち時間が2段進む | 違反（`OneBackoffPerAttempt`） |
| `current-nil-enqueue.cfg` | BUG-C2。`requestPending` の中などで `fail()` した後、裏の接続先に RequestAck 付きのスナップショットが来ると、nil の接続に `enqueue` する（`:431-435`） | 違反（`NoEnqueueOnNil`、6手） |
| `input-order.cfg` | 監査の一覧にない（モデル上の可能性）。2つの修正を入れても、`fail()` の前に古い接続へ書いたキーより、新しい接続で打ったキーが先にサーバーで処理されうる。入力の受領番号は接続ごと（`machine_writer.go:26-29`）で、2本の間の順序は守らない。サーバーが実際に新しい接続を先に読むかは、モデルの外では確かめていない。コードは 2db32e34 で直した（client ごとの番号 `input_order` で、処理済みより古い番号のキーを捨てる）が、モデルにはこの修正の定数が無いので、この cfg は修正前の動きの記録として違反のまま | 違反（`InputsInOrder`、14手） |
| `fixed.cfg` | 直した後（今のコード）: `fail()` が `attempt` を上げ、RequestAck の返事の前に接続を確かめる。上の性質と活性 | 違反なし（10,362状態） |

今のコードに当たる設定: `fixed.cfg`（`FixFailBumpsAttempt` は f2676c9b、`FixNilGuard` は 5ca6021b）。接続をまたぐ入力の順序（2db32e34）は、通る cfg が無く Go の試験（`TestDisplayInputOrderAcrossConnections` など）だけで確かめる。サーバーか client の片方が `input_order` を持たない時は、接続ごとの受領番号のまま。

- 有界化: `start` は2回まで、接続ごとのスナップショットは1通、キーは2つ。接続先は1つで、active かどうかは切り替えで変わる。
- 省いたもの: SSH の承認、upgrade の入力の保存と送り直し、`restartInput`、プローブの時刻、待ち時間の長さ（何段進んだかだけを数える）、マシンの切り替えの要求（`pending`、BUG-C3）。

## mail-delivery: メールとジョブ通知の配達

`ikesu send` のメール（room default）と `ikesu run` の完了通知（room jobs）が、ペインへ届くまでを表す。対象は DB の行、in-flight の印、epoch、mailWorker、PTY writer、ack、`ikesu inbox` の取り出し、live handoff、止めてからの再起動、落ちた時の復旧（`internal/server/mail.go`、`handoff.go`、`server.go`、`internal/dispatch`）。定数 `Fix*` で、今のコードと直した後の動きを切り替える（`FixForeground`: 前面がエージェントでなければ積まない・書かない。`FixAckBeforeClose`: 止める時に mailAckWG を待ってから store を閉じる。`FixHandoffAck`: ack していない write の ID を handoff の結果に載せ、引継ぎ先が書いた時に ack する。`FixFailGone`: ペインが消えた default の queued も failed にする）。

| 設定 | 何を表すか | 結果 |
|---|---|---|
| `b1-stale-report.cfg` | B1。エージェントが idle を報告した後に終わった。報告が残るので、シェルに向けてメールを積む | 違反（`NoStaleReportApply`） |
| `b2-job-to-shell.cfg` | B2。報告も検出も無いシェルのペイン（状態 unknown）へ、ジョブの通知を書く | 違反（`OnlyToAgents`） |
| `b5-restart-dup.cfg` | B5。PTY に書いた後、ack の前に store を閉じる（`server.go:885`）。次のサーバーが同じペインへもう一度書く | 違反（`NoDup`） |
| `b5-handoff-dup.cfg` | B5 の handoff 版。柵（`handoff.go:261-265`）は ack に失敗済みの行しか見ない。PTY に書き終えて柵を待つ ack が残ったまま、引継ぎ先が in-flight の印なしにスイープして、もう一度書く。mailAckWG を待つ修正を入れても起きる | 違反（`NoDup`） |
| `handoff-lost-transferred.cfg` | 監査の一覧にない。引継ぎ先へ移したバイトを、旧サーバーが `ErrPTYInputTransferred` を配達済みと見なして先に delivered にする（`mail.go:220-222`）。引継ぎ先が書く前（`server.go:792`）にペインが閉じると、書かれないまま配達済みになる | 違反（`DeliveredImpliesWritten`） |
| `b7-closed-pane-queued.cfg` | B7。閉じたペイン宛ての default メールが、ずっと queued のまま残る。そのペイン ID も予約されたまま | 違反（`GoneFails`、活性） |
| `current-safety.cfg` | 修正前のコードで、ペインの閉じ・ID の再利用・inbox だけを動かす。宛先違い・二重・順序違いは起きない | 違反なし（2,091状態） |
| `current-jobs-gone.cfg` | 修正前のコードでも、閉じたペイン宛てのジョブ通知は failed になっていた | 違反なし（58,697状態） |
| `fixed-agents.cfg` | 直した後（今のコード）。前面の確認と、閉じたペイン宛ての failed 化 | 違反なし（29,153状態） |
| `fixed-handoff.cfg` | 直した後（今のコード）の live handoff | 違反なし（13,987状態） |
| `fixed-restart.cfg` | 直した後（今のコード）の再起動（ack を待ってから閉じる）と、落ちた時 | 違反なし（22,747状態） |

調べる性質:
- `NoDup`: 同じメールを PTY に書く回数と inbox で渡す回数の合計は1回まで。落ちた時は at-least-once なので除く。
- `NoWrongTarget`: 行が指すペインと世代にだけ書く。
- `OnlyToAgents`: 前面がシェルのペインに書かない。`NoStaleReportApply`: 前面がシェルのペインに default メールを積まない。
- `FIFO`: 同じ宛先の default メールは送った順に書く。
- `DeliveredImpliesWritten`: delivered の行は、書いたか、取り出したか、PTY writer の中にある。
- `GoneFails`（活性、Sweep に `WF`）: 宛先のペインが消えた queued は、いずれ queued でなくなる。

直した版から修正を1つずつ外すと、対応する性質が違反になることも確かめた（空振りでない）。

今のコードに当たる設定: `fixed-agents.cfg`・`fixed-handoff.cfg`・`fixed-restart.cfg`。4つの定数はすべてコードに入った（`FixForeground` は B1 の 95490b52 と B2 の de6f22d6、`FixAckBeforeClose` は f927fc2f、`FixHandoffAck` は 92a38104、`FixFailGone` は B7 の 8f41b894）。`b1`・`b2`・`b5-*`・`b7`・`handoff-lost-transferred`・`current-*` は修正前のコードの記録で、行番号も修正前のもの。

- モデルの外の修正の細部: 止める時の ack の待ちは5秒まで（DB が答えなければそのまま閉じる）。handoff の final の送信に失敗したら、渡したメールを取り消して古い側が自分で ack する（8fed52be）。どちらも Go の試験だけで確かめる。

- 監査の一覧に近いが別の窓（推測、修正前）: 状態の判定は Apply（`mail.go:853`）だけで行い、`deliverMailWrite`（`:172-216`）には状態も前面の確認も無かった。Apply の後、書く前にエージェントが終わると、報告が古くなくてもシェルへ書く。`FixForeground` は書く時にも確認する形にし、今のコードも PTY に書く直前に前面を確かめる。確かめてから書くまでの短い窓は残る。
- 省いたもの: PTY writer の受け取りと書き込みの間の前面の確認、入力中の待ち（MailInputActive）、Codex セッションの例外、mailCh が満杯の時、名前での宛先解決とラベル（B6）、working・done の状態、SQLite の一時的なエラー、B10（job-lifecycle で扱う）。サーバーの入れ替わりは1つの実行につき1回。範囲はペイン1つ、メール1〜3通、世代2つ。

## job-lifecycle: `ikesu run` のジョブ

ジョブの行（queued・running・cancelling・exited・cancelled）、裏のプロセス、取消の監視、サーバーの live handoff と再起動を表す（`internal/server/jobs.go`・`job_runner.go`・`job_supervisor.go`・`job_monitor.go`・`job_loss.go`、`internal/dispatch/job_completion.go`、`internal/cli/run.go`）。

- 管理ジョブ: 背景の `ikesu run`。監督 → runner → 本体の順に起動し、runner が `.runner` と `.result` を書く。
- 管理外ジョブ: `ikesu run --pane`。ペイン内のラッパーが行を running にして、自分で完了させる。
- PID の再利用は、空いた PGID を無関係なプロセスが取る形で表す。起動時刻での照合は、持ち主どうしの比較で表す。
- 定数 `Fix*` で直した後の動きを切り替える（`FixIdentity`: 起動時の同一性を保存し、信号の前に照合する。`FixOrphanNotice`: abortOrphanedJobs を CompleteJob にして通知を作る。`FixPaneLost`: グループが消えたペインのジョブをサーバーが終わらせ、通知を作る。`FixResumeCancel`: ペインのジョブの取消を reconcile が再開する。`FixCancelIdempotent`: cancelling への cancel は成功を返す。`FixStartAbort`: 起動の失敗では子を殺して回収してから行を終える）。

| 設定 | 何を表すか | 結果 |
|---|---|---|
| `current-holds.cfg` | 修正前のコード。背景1件＋ペイン1件、再起動1回、handoff1回。通知は高々1件、行は SQL の `WHERE` どおりにだけ動く、終わった行は変わらない（終了後の cancel は何もしない） | 違反なし（364,786状態） |
| `current-b8-pid-reuse.cfg` | B8。ペインを閉じた後に PID が再利用され、cancel がその時点の同一性で無関係なグループへ TERM を送る | 違反（`SignalOnlyOwned`） |
| `current-b10-restart-orphan.cfg` | B10/J07。再起動の abortOrphanedJobs が、ペインのジョブを通知なしで cancelled にする | 違反（`NoticeExactlyOnce`） |
| `current-j02-pane-closed.cfg` | J02（今のコードでも未実装）。ペインを閉じるとラッパーが CompleteJob の前に死に、行が running のまま残る | 違反（`JobsEnd`、活性） |
| `current-j02-pane-db-fail.cfg` | J02（今のコードでも未実装）。ラッパーが DB を開けず、行が queued のまま残る | 違反（`JobsEnd`、活性） |
| `current-handoff-stops-pane-cancel.cfg` | 監査の一覧にない。ペインのジョブの取消の途中で handoff すると、`stopJobMonitors`（`handoff.go:192`）で finishCancel が止まり、引継ぎ先も巻き戻しも再開しない（reconcile は `.runner` のある行だけ、`job_runner.go:363-373`）。行は cancelling のまま、TERM を生き延びた子は KILL されない | 違反（`CancelCompletes`、活性） |
| `current-j03-cancel-twice.cfg` | J03（今のコードでも未実装）。cancelling のジョブへの2回目の cancel がエラーになる | 違反（`CancelIdempotent`） |
| `current-start-fail-race.cfg` | 監査の一覧にない。起動の handshake がサーバー側で失敗すると、runner が子を殺す前に finishJob（`jobs.go:124-126`, `:176-181`）が行を cancelled にする（`job_runner.go:164-185` と並行） | 違反（`CancelledImpliesDead`） |
| `fixed.cfg` | 6つの修正をすべて入れた目標の設計（今のコードではない）。背景1件＋ペイン1件、PID 再利用、再起動、handoff。安全性すべて | 違反なし（113,446状態） |
| `fixed-live-pane.cfg` | 目標の設計、ペイン1件。すべてのジョブと取消が終わる | 違反なし（504状態） |
| `fixed-live-managed.cfg` | 目標の設計、背景1件。同じ活性 | 違反なし（1,717状態） |

- 不変条件: `NoticeAtMostOnce`・`NoticeExactlyOnce`（終わった行には通知がちょうど1件。起動の API がエラーを返したジョブは除く）、`SignalOnlyOwned`、`CancelledImpliesDead`、`CancelIdempotent`、動作の性質 `LegalTransitions`・`TerminalAbsorbing`。
- 活性（`FairSpec`）: `CancelCompletes`（cancelling ~> cancelled）、`JobsEnd`（queued・running・cancelling ~> 終端）。公平性はコードが自分で進める手だけに置き、利用者と環境の手（cancel、ペインを閉じる、PID 再利用、runner の停止、DB の失敗、起動の失敗）には置かない。本体のコマンドは必ず終わると仮定する。
今のコードに当たる設定: 無い。入った修正は4つ（`FixIdentity` は B8 の 0338885f、`FixOrphanNotice` は B10 の afe3396e と e5cffd7d、`FixResumeCancel` は ad7c60ea、`FixStartAbort` は ff8ad087）で、`FixPaneLost`（J02）と `FixCancelIdempotent`（J03）はまだ無い。`fixed*.cfg` はこの2つも入れた目標の設計なので、今のコードの根拠にしない。`current-j02-*`・`current-j03-*` は今のコードでも違反する。そのほかの `current-*` は修正前のコードの記録で、行番号も修正前のもの。入った4つだけを有効にした組み合わせ（`fixed.cfg` と同じ範囲）は、手元の TLC で `NoticeAtMostOnce`・`SignalOnlyOwned`・`CancelledImpliesDead`・`LegalTransitions`・`TerminalAbsorbing` が違反なし（174,457状態）だったが、`.cfg` はまだ置いていない。

- 監査の一覧に近い所見（修正前）: abortOrphanedJobs は TERM を生き延びた子がいる cancelling の行も cancelled にしていた（`CancelledImpliesDead` にも反する）。起動中に落ちて残った queued の行は対象外だった。e5cffd7d で、グループが消えてから終え、queued の孤児も含めるようにした。
- 前提: run.start・run.cancel・liveHandoff は app ループ上で直列に動く（`handlers.go:13`）ので、handoff は起動の途中には始まらない。再起動では、起動中の runner は次のサーバーが起動する前に子を殺し終える。
- 省いたもの: グループを抜けた孫、TERM・KILL の待ち時間（効くか生き延びるかの非決定）、24時間の掃除、upgrade ジョブ、通知の配達（mail-delivery で扱う）、OS の再起動（boot ID）、B9。有界化はジョブ1〜2件、PID 1〜3、再起動と handoff は各1回。

## mobile-session: 中継と bridge と電話の接続

`apps/relay/src/room.js` の1部屋、bridge の `internal/bridge/android`（relay.go・hub.go）、電話（RelayLink.kt）を1つのモデルにする。relay-slots に次の4つを足した（relay-slots はそのまま残す）。
- pair 役の接続
- bridge がいない時、切れた時、別の bridge に置き換えられた時
- 握手が bridge に届く順番。実装どおり、後から握手を終えた接続が、同じ端末のほかの接続を切る
- 端末の一覧の流れ。devices.json、hub が読み込んだ一覧、bridge が送る ALLOW、中継が守る一覧

定数 `Fix*` で直した後の振る舞いに切り替える（`FixHsOrder`: 握手は古い接続だけを切り、新しい接続がもう ready なら自分を閉じる。`FixAllow`: 接続時の ALLOW の送り直しと SetAllow を同じロックで書く。`FixReplace`: replaced で閉じられた bridge はつなぎ直さない。`FixBuffer`: 中継が1通目を bridge が来るまで持つ）。

| 設定 | 何を表すか | 結果 |
|---|---|---|
| `hs-order-current.cfg` | BUG-B07。半開きの古い接続の握手が遅れて届き、電話が今使っている新しい ready な接続を切る | 違反（`NoLiveEvicted`、7手） |
| `hs-order-fixed.cfg` | `FixHsOrder`。スマホ2台、MAX_APPS=2 | 違反なし（19,539状態） |
| `allow-current.cfg` | BUG-B06。接続時に写した一覧の送り直し（`relay.go:187`, `:202`）が、取り消し後の SetAllow より後に届き、取り消した端末が中継の一覧に残る | 違反（`AllowFresh`、6手） |
| `allow-fixed.cfg` | `FixAllow` | 違反なし（11,284状態） |
| `no-bridge-current.cfg` | BUG-R1。bridge がいない時に届いた1通目を中継が捨てるが、接続は枠に数えたまま残す | 違反（`NoLostHandshake`、2手） |
| `no-bridge-live.cfg` | 今のコードの活性だけ。握手の10秒と中継の30秒の時間切れで、待てば終わる | 違反なし（9,207状態） |
| `no-bridge-fixed.cfg` | `FixBuffer`。活性も見る | 違反なし（3,604状態） |
| `pair-lockout.cfg` | 今のコード。登録済み1台と QR で登録中の1台、MAX_APPS=2。pair 役を含めても、ずっと続く締め出しにはならない（握手の時間切れか pairing の終了、最長約5分で空く） | 違反なし（52,660状態） |
| `two-bridges-current.cfg` | BUG-B08。同じ部屋の bridge 2つが互いを置き換え続け、そのたびに全アプリが 1012 で切れる | 違反（`BridgeSettles`、活性） |
| `two-bridges-fixed.cfg` | `FixReplace` | 違反なし（70状態） |
| `all-fixed.cfg` | 4つの修正をすべて入れる。スマホ2台、取り消し、回線と bridge の切断も入れる（bridge は1本。2本は two-bridges-fixed で見る） | 違反なし（258,630状態） |

- 性質: `NoLiveEvicted`、`AllowFresh`（一覧が落ち着いて bridge がいれば、中継の一覧は devices.json と同じ）、`RevokedNotReady`、`NoLostHandshake`、`NoStableLockout`（pair 役を含む。電話の数が MaxApps 以下の時だけ意味を持つ）、`SlotBound`、`Consistent`。活性（`LiveSpec`、タイマー・読み取りループ・再接続に `WF`）: `HeldSocketResolves`（電話が持つ接続は、いずれ ready になるか無くなる。成り立つ）、`BridgeSettles`（bridge はいずれ置き換え合いをやめる。今のコードの bridge 2本では成り立たない）。
- B09 は落ち着いた状態の違反としては出なかった。device を結び付けるまでを1手にまとめたので、`hub.go:853-866` の窓そのものは調べていない。中継が ALLOW を処理するまでの短い間は、取り消した端末が ready のままになりうる。
- 省いたもの: 時刻（10秒・20秒・30秒の時間切れは、いつ起きてもよい1手）、レート制限・大きさの制限による切断、MaxSessions=16 と握手の失敗の数え上げ、pairing の枠と登録で端末が増える流れ、Noise の中身、Cloudflare 側の半開きの時間切れ、BUG-B05、B10〜B12、別々の devices.json を持つ2つの bridge、Durable Object の hibernation。接続の試行は MaxSockets 回まで。

## COVERAGE.json: 検証の網羅表

`docs/formal/COVERAGE.json` は、ikesu の入口（API メソッド・CLI・画面の操作・中継やアプリ）ごとに、守るべき性質・証跡・検証の区分・残りの危険を1行ずつ書いた台帳。`cmd/`・`internal/`・`apps/` の Go パッケージは、どれかの行の `packages` に入るか、`exclusions` に理由つきで載る。`internal/api` の `Method*` 定数は、すべてどれかの行の `api` に入る。

| 区分 | 意味 | 必要な証跡 |
|---|---|---|
| `proven` | Lean の定理が性質を証明し、`Audit.lean` が確かめる | `lean`（今は画面分割だけ） |
| `bounded` | 有限の範囲を全部調べた。TLA+ の違反なしの `.cfg`、または有限の領域を全列挙する Go テスト | `tla` か `exhaustive` |
| `tested` | 例・性質・fuzz の試験だけ。乱数の seed を並べる性質テストはここ | `go-test`・`go-fuzz`・`file-test` |
| `unverified` | 自動の証跡がない。残りの危険を書いておく | なし |

- `bounded` の TLA+ は、モデルがコードを抽象化している。何を省いたかを `limits` に書く。違反を期待する `.cfg` は、検査器も `bounded` の証跡に数えない。今のコードを表す違反なしの `.cfg` が無い性質（直す前のコードのモデル `current-*` しか通らないものを含む）は `bounded` にしない。
- `configs` は、証跡がどこで走るかを表す。キーは台帳の先頭の `configs` で宣言し、CI のジョブ名か `script:<path>`（Mac mini の `scripts/test-go.py` など、CI の外の実行役）に結び付ける。`internal/server`・`internal/client`・`internal/tui`・`internal/runtime` の試験は CI では走らず、`darwin/arm64-mini` だけで走る。
- `residual_risk` は空にできない。分かっている未修正の不具合はここに書く。
- 検査器は fail closed。見つからない証跡、区分に足りない証跡、どの行にも入らないパッケージや API メソッド、違反を期待する `.cfg` が1つもない TLA+ のフォルダ（空振りの防止）、存在しない CI ジョブは、すべてエラーにする。

```
cd tools/assure && go run ./cmd/ikesu-ledger coverage --root ../..
```

`scripts/assure.sh check`（CI の `assure` ジョブ）は、Lean の監査のあとで `--lean-audit` を付けてこの検査を流す。この時、`lean` の証跡は `Audit.lean` が実際に出力した定理だけが通る。付けずに流すと、`docs/formal/lean` の `theorem` 宣言を探す。
