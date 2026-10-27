# 実物の操作比較

複数クライアントの寸法基準は Mac mini で
`python3 tests/parity/multi_client_size.py 配布版の絶対パス 出力先` を実行する。
末尾に `extra` を付けると、基準画面の切断と別タブの表示・resize を測る。
別 HOME・専用ソケット・実PTYを作り、sound と toast を無効化し、pasteboard への接続を sandbox で拒否する。
マウス・キー・貼り付け・focus の入力列と、PTY 内の `stty size` の生ログを保存する。
各採取点は末尾3サンプルの一致を要求し、終了時は隔離サーバーを正常停止する。
比較対象は herdr の配布版 0.2.66（実装ソースは読まない）。
`python3 tests/parity/multi_client_size_gate.py 証拠の親ディレクトリ 変更後の基本観察ディレクトリ名 変更後の追加観察ディレクトリ名`
で操作ごとの寸法と非表示ペインの不変性を検査する。
親ディレクトリ内の `reference-final` と `reference-extra` に同じ手順の herdr 観察を置く。
右サイドバー等の既存表示領域は製品ごとに単独ペインで採取し、異なる幅を同一の値と扱わない。

段階3（マウス）はminiの `src/stage3` で `stage3_observe.sh 出力先 ケース名...` を使う。
`PARITY_CONTROLLER_SESSION_ID` に現在の検証済みセッションIDを渡す。
通知のケースでは未指定なら採取前に停止する。
店長設定（Ctrl+T prefix、80% popup、tab bar、tokyo-night と custom 色）をコピーし、
`--silent --clipboard-sandbox` で音とpasteboardへの接続を隔離する。
隔離モードは実クリップボードを読み取らず、証拠のハッシュを `null` として記録する。
serverの初期ワークスペースが存在するときは再利用し、両製品の公開番号をそろえる。

ケースは `stage3-wheel`、`stage3-wheel-local`、`stage3-workspace`、`stage3-arrows`、
`stage3-sidebar-bars`、`stage3-modifier`、`stage3-pane-scroll`、`stage3-toast`。
修飾キー比較だけControlによる右クリック転送を追加し、通知比較だけ画面内配信へ変更する。
`stage3_mouse_gate.py ケースの出力先 wheel|workspace|arrows|sidebar-bars|modifier|pane-scroll|toast`
が転送バイト・選択セル・タブ順・スクロール行・通知の前後を検査する。
`stage3_config_gate.py 出力先` は実際に使われた設定・隔離・popup寸法を検査する。

段階3のレビュー修正は `stage3-modifier-interrupt`、`stage3-pane-scroll-local`、
`stage3-thumb`、`stage3-thumb-local` も同じスクリプトへ渡す。
`stage3_mouse_gate.py` の対応する検査名は `modifier-interrupt`、`pane-scroll-local`、
`thumb`（両モード共通）。Control+右押下へのホイール・左・中ボタン割り込みは
実アプリ受信バイトを比較し、余白は接続表示と単独起動の先頭行を別々に固定する。
つまみ本体は両モードで掴んだ4セルの位置を維持することをセル座標で検査する。
`compare.py` の生の画面差分も残し、番号や文言の差を同一と偽らない。
`tab-drag-release` と `tab-drag-five-overflow` は既存ドラッグの回帰用に再実行する。

台帳と実物の違いはRESULT.mdへ記録する。接続表示のホイール・押下・一覧バーと、
単独表示のホイールは別条件として判定し、未観測の条件へPASSを広げない。


段階6b（名前入力・貼り付け・設定・navigator・ヘルプ）はminiの`src/stage6b`で
`sh tests/parity/stage6b_observe.sh 出力先`を実行する。`stage6b_cases.py`が同じ入力を
両製品へ送る手順を生成し、店長設定のコピー・一時HOME・貼付sandbox・サーバー接続を使う。
navigatorだけは競合する`prefix+g`を避けてgotoを`prefix+o`に置く。
`k22-user`は元の競合設定、`k22-nav`はnavigate再割当でヘルプと実操作を確かめる。
`stage6b_fixture.py`は隔離socketだけに25個の実workspaceを作り、
`stage6b_paste_recorder.py`は実shell-PTYへ届いた入力を記録する。
`python3 tests/parity/stage6b_gate.py 出力先`が選択行・検索条件・保存値・背後への配送を検査する。
`sh tests/parity/gate-stage6b.sh 出力先`は整形・vet・全test・raceのログを残す。
性能は`stage6b_perf_launch.py 70579feのgit-archive.tar`でminiの負荷を確認し、
4未満ならmini、それ以外ならlinux-benchでperf-lock.py経由の相対検査を行う。
実クリップボードを使用した非空テキストのCmd/Ctrl+V挿入はこのsandbox観察では証明しない。
private-fileの依存注入テストと、sandbox下でのキー漏出検査は別の証拠として扱う。
親がminiのGUIクリップボード使用を明示許可した追加確認は、miniで
`python3 tests/parity/stage6b_native_clipboard.py 出力先`を実行する。
SSHユーザーとGUIユーザーの一致を確認し、全item/typeを権限0600で保存してから、
pbcopy/pbpasteとNSPasteboardの同一文字列を照合する。両製品のCmd/Ctrl+Vを観察後、
元の全形式データへ戻して完全一致を`proof.json`に記録する。
`original-pasteboard.json`は元の内容を含むためmini外へコピー・表示・コミットしない。
この追加確認は実pasteboardを読むため`--clipboard-sandbox`を付けない。

段階4（サイドバー）はminiの `src/stage4` で `stage4_observe.sh 出力先 ケース名...` を使う。
`PARITY_CONTROLLER_SESSION_ID` に現在の検証済みセッションIDを渡す。
店長設定（Ctrl+T prefix、slim、priority、透過カード、タブバー）をコピーし、同じstepsを両製品へ送る。
カスタム行だけは同じ設定へ観察用の `ui.sidebar` 行を追加する。
段階4のrunnerは `observe.py --silent` で隔離設定だけに音の無効化を追加し、
ikesuには既存の `IKESU_DISABLE_SOUND=1` も渡す。元の店長設定は変更しない。
既存の音設定が有効なら起動前に拒否する。`stage4_silence_gate.py` は両製品が
実際に使用した設定ファイルの `ui.sound.enabled=false` とagent別の有効化が無いことを検査する。
ケースは `controls`、`collapsed-agents`、`agent-scroll`、`custom-pane`、`custom-workspace`、
`custom-dim`、`focus-agents`、`custom-focus`、`named-tab`、`worktree-active`、`worktree-selected`、`panel-switch`、
`job-owner`、`custom-git`、`git-default`、`job-schema`、`job-unknown`、`job-minute`、`job-cancelling`。
各 `stage4_*_gate.py` は対象条件だけを検査し、未観察の条件へPASSを広げない。
`gate-stage4.sh 出力先` はminiのgofmt・vet・全test・raceを保存する。性能検査は別にperf-lock.py経由で行う。

0.2.57のサーバー画面では見出しの密度・sort・折り畳みボタンは非表示だった。
agentの既定カードは2行だが、ホイール移動は1物理行で、途中行も先頭になる。
agent/jobs切替ではagentのスクロールだけが先頭へ戻り、jobsの位置は保持された。
これらは台帳の旧説明へ合わせて変更しない。
`job-unknown` は実際に完了したジョブの隔離SQLiteから終了コードだけを除いた保存状態を観察する。
ジョブの保存時刻を改変して実在する長時間ジョブの証明に使う手順は含めていない。
`job-minute` は実120秒ジョブを61秒後に撮影し、開始記録と採取時刻、実行中の`1m`、
採取後の取消とrunner group消滅を検査する。完了後の古さを実行時間と取り違えない。
時・日単位の実物比較はこの手順だけでは検証されない。

段階1の0.2.55比較は `stage1_observe.py` と `stage1_hosts.py` をminiで使う。
`stage1_cases.py 出力先` がキー形式・popup・Page操作・分割マウス等の手順を生成し、同じstepsを両製品へ流す。
`stage1-host.steps` のtmux比較は `stage1_hosts.py` が専用socketの実tmuxを起動する。
WezTermはホスト識別情報による条件比較であり、WezTerm GUIでの確認を意味しない。
`stage1_host_gate.py 出力先` は起動と終了の全キーボード要求列を検査する。
`stage1_navigation_gate.py 出力先` は履歴の全行ラベル・受信バイトとpopupの枠数・Escの配送を比較する。
`stage1_timing_measure.py 出力先` は送信と実paneへの配送時刻を保存し、単なる待ち時間の足し算を遅延としない。
popup・kittyの終了時には実物がキー解放を合成するため、操作中の配送は保存画面の取得時刻まで、終了時の配送はそれ以降として別々に読む。
`keyboard_lifecycle.py` はpane自身が要求を変更する。kitty全キー要求を出したshellへ通常文字で解除コマンドを打つ手順は使わない。
`sh tests/parity/gate-stage1.sh 証拠ディレクトリ` はminiでgofmt・vet・通常test・raceを全実行し、失敗した検査も保存する。

Mac mini の隔離領域で実行する。herdr の実装・テストは読まず、配布バイナリと ikesu に同じ `*.steps` を流す。依存ライブラリを追加しない。

```sh
cd ~/bench-terrace.noindex/src/look
export PATH="$HOME/bench-terrace.noindex/tools/go/bin:$PATH"
go build -o ../../work/ikesu-parity ./cmd/ikesu
(cd tools/bench/ptyrun && go build -o "$HOME/bench-terrace.noindex/work/ptyrun-parity" .)
python3 tests/parity/observe.py \
  --herdr ../../work/herdr-0.2.24 \
  --ikesu ../../work/ikesu-parity --ptyrun ../../work/ptyrun-parity \
  --steps tests/parity/menu.steps --out ../../work/parity-menu --clipboard-sandbox
python3 tests/parity/compare.py ../../work/parity-menu
```

0.2.24 の全面流し直しは `rerun_0224.py` を使用する。既存の保存手順と全 `*_cases.py` の生成手順を、既定設定・店長の比較用設定で観測する。socketを使う手順はserver、それ以外はlocal/serverの両方。全起動にclipboard sandboxを適用し、差・未観測をindex.jsonに残す。セルの差を自動で合格へ置き換えない。`--only` は修正後の指定手順の再実行に使う。

```sh
PARITY_CONTROLLER_SESSION_ID=<現在の検証済みsession-id> python3 tests/parity/rerun_0224.py \
  --herdr ../../work/herdr-0.2.24 --ikesu ../../work/ikesu-parity \
  --ptyrun ../../work/ptyrun-jobs-final \
  --config-file ../../work/look-0224/compare-config.toml \
  --out ../../work/look-0224/all-parity
```

このrunnerは性能を実行しない。look-0224 の親の範囲指示により、性能は親が測る。既存gateのTestRelative部分は本作業で実行しない。observe.pyは各結果へ配布版・binary hash・設定をreference.jsonに記録する。

`sidebar-card-states`・`sidebar-card-menu`・`sidebar_theme_cases/` の単独起動は、比較用設定の密度が slim なら `[slim]` → `[full]` の順で切り替えて開始時の密度へ戻す。実行した手順を `configured-density.steps` と index.json に保存し、同じ手順を両製品へ送る。endpoint に密度ボタンが無いことによる失敗は未達のまま残す。

`sidebar-width` の折畳み往復は両製品にある prefix+b を使う。旧固定座標に endpoint の折畳みボタンは無いため、この比較をマウスでの折畳みの証明にはしない。`jobs-panel`・`jobs-success`・`popup-editor` は実 API 応答を各製品の証拠 JSON へ保存し、応答の固有 ID・項目順を描画の差へ混ぜない。ジョブのリサイズ前には実 clear を送る。ログ popup 内の固有値や実測時刻は既存のログ・時刻検査で判定し、全セルの差を自動で合格へ変えない。

`--steps` を他の手順に替えて繰り返す。herdr バイナリが無ければ `NOT_RUN` として飛ばす。出力先には両方の実行手順・画面テキスト・実行ログが残る。compare.py は画面の全文差と観測文字列の個数を出し、異なる項目の意味を自動で同一扱いにしない。ワークスペース名・ペインID等の動的差とメニュー項目の差は、結果表で区別する。

HOME、XDG、状態ディレクトリ、ZDOTDIR、作業ディレクトリは実行ごとに一時領域へ隔離する。0.2.24の初回案内を閉じるEnter1回だけherdrの前処理とし、操作本体は同一。`--no-session` で起動し、ptyrunが起動したアプリを終了させる。実行者の設定・通常のherdrソケットを利用しない。端末出力の捕捉だけではnative clipboard書込みを隔離しない。yankやマウス選択releaseを含む比較には、下記の親承認済みsandboxを必ず付ける。

コピーの比較は `observe.py --clipboard-sandbox` で行う。UIと隔離serverをともに `sandbox-exec -p '(version 1)(allow default)(deny mach-lookup (global-name "com.apple.pasteboard.1"))'` で起動する。実行前には同じsandboxの子shから実pbcopyがrc=1で拒否されることを確かめる。実pbpasteの出力は内容を表示・保存せずSHA256だけを取り、開始前と各製品の終了後に比較する。変化後のハッシュがその比較で捕捉したコピー内容と一致したら全体を止めて親へ報告する。一致しない外部の変化は記録だけにして続行し、自分で復元しない。sandbox-probe で pbcopy の拒否を確かめられなければ全体を止めて親へ報告する。`clipboard-guard/` に起動プロファイル・拒否結果・ハッシュ、各製品に終了とserver.stop応答を保存する。OSC52はptyrunのrawへ捕捉し、利用者の端末へ転送しない。pbcopy拒否が画面に及ぼす影響も差として記録する。旧 `--clipboard-guard` のPATH捕捉は実herdrのpbcopy呼出を捕捉できず停止した経緯があり、sandbox比較の代わりには使わない。

`resize COLS ROWS` はPTYと画面エミュレーターを同時にリサイズする。画面キャプチャの寸法も変更後の値になる。`mouse` は端末が交渉したモードで送り、固定セルの `click`/`rclick` は `-pixel-mouse=false` で使う。

性能比較は `perf.sh` をminiで実行する。事前に `git archive 70579fe` のtarを `work/look-baseline-70579fe.tar` へ置く。同じGo、同じ `go build` 引数で基準と対象をビルドし、SPEC P1の `TestRelative` を全項目実行する。

`--server` は同じ一時領域に専用サーバーを起動し、実APIの `workspace.create` で比較用workspaceを作る。所有領域の `herdr.sock` / `ikesu.sock` だけに接続し、終了時に `server.stop`、PIDの終了と応答を `cleanup.json` へ保存する。通常の稼働中サーバーには接続しない。`socket_action.py` はその領域から継承したソケットとペインIDだけを使う。

`clicktext "表示ラベル"` は保存画面内で一意に見つかった行をクリックする。見つからない、または複数行なら失敗し、別項目で代用しない。`prefix_cases.py` / `probe-prefix.sh` はprefix後のキーを個別起動で調べる。実行していない手順は比較済みとしない。

`copy-detail.steps` は移動・検索・選択解除・終了だけを調べる。選択範囲のyankとマウス選択のreleaseは含めない。コピーの実行は別のsandbox付き手順と、実行ごとの証拠で確認する。

`measure.py 出力先` は画面の行数・セル幅・枠の座標と寸法・ペインタイトル・下部行・helpの行・確認用入力文字列を数値と文字列で記録する。各フィールドの一致だけを判定し、画面全体や操作全体の合格へ拡張しない。動的なペイン名等は全文差とあわせて結果表で確認する。

`cells 保存先.json` は端末エミュレーターのセル内容・幅・色・属性を保存し、文字だけで確認できない選択の位置を測定する。`terminal.raw` は端末出力を保存し、OSC 52などを通常の端末へ転送しない。no-sessionでの起動cwdは両方とも隔離HOMEへ揃える（herdrが初期shellをHOMEで開くため）。永続サーバーの比較workspaceは明示cwdで作る。

`cell_styles.py 出力先 screen label` は一意な共通ラベルの先頭セルの色・属性を比較し、不一致または未観測でexit 1を返す。座標も出力するが、項目数が違うメニューの座標は一致扱いにしない。`navigator_cases.py` / `probe-navigator.sh` は操作ごとに二つの実shell paneを新しく起動し、前の検索やモードが次の操作へ混入するのを防ぐ。

click/rclick/mouseの座標は1始まり、screen/cells/measure.pyの保存座標は0始まり。上端タブバーはクリック手順ではy1であり、y0を指定しない。

`navigator_compare.py 出力先` は navigator の枠を実物画面から検出し、枠全体の文字・セル幅・色・属性を比較する。Settings は `--title ' settings' --result settings-comparison.json` を付ける。`PASS` は観測した枠の全セル一致、`DIFFERENT_CELLS` は差あり、`NOT_OBSERVED` はその枠を観測できなかった画面を示す。枠が閉じた画面や設定保存の正しさを、この判定で合格扱いにしない。

`region_compare.py 出力先 --rect x,y,width,height --screens 保存名...` は指定した実測領域の全セルを比較し、省略せず差を保存する。折り畳みは `0,0,4,45`、60列のmobileヘッダは `0,0,60,2` を既取得画面で測った領域として使用する。これは領域比較であり、領域外や未実行操作の合格を意味しない。

要素ごとの通常検証・観測・相対性能は `gate-settings.sh`、`gate-navigator.sh`、`gate-sidebar.sh`、`gate-menu-detail.sh`、`gate-help-detail.sh` で繰り返す。比較結果の `DIFFERENT_CELLS` や `NOT_OBSERVED` はジョブのexit 0でも未達として確認する。結果の表と元の画面を見て判断し、テスト終了だけで完全一致としない。

通常テストは `go test -count=1 ./...` としてキャッシュを使わず実行する。E2E は TestMain 内で比較対象の外部バイナリをビルドするため、Go のテストキャッシュだけでは新しい実装の操作を確認できない。過去のキャッシュ利用結果を新しいバイナリの回帰確認として扱わない。

`gate-copy-safe.sh` はクリップボードへ書き込まない12手順と、nested vt の検査・通常検査・相対性能を実行する。`copy_cells_gate.py 出力先 手順ファイル` は手順にある全保存名が双方に存在することを必須にし、タブバーと下部ステータス以外のペイン全域の文字・幅・スタイルを厳格に比較する。高さ変更、全画面コピーからの復帰、日本語の単語移動、選択の開始と解除も含む。コピーの実行自体と選択releaseは検証範囲に含めない。

`gate-overlays.sh` は確認ダイアログと名前入力の通常検査・比較・相対性能を実行する。確認の detail は ikesu SPEC の製品名読み替えを保持し、各製品名を含む正確な全文とスタイルを別々に検査する。それ以外のセルは一致を必須にする。Main メニューの比較結果は観察として保存し、メニュー項目の差をこのゲートの合格へ含めない。`confirm-navigation.steps` は矢印・Tab・内側クリック・右クリック・取消ボタン・再表示を追加観察する手順であり、実行と結果の検査が済むまでは未検証とする。

agent-summary.steps は隔離サーバーへ実API `pane.report_agent` を送り、報告された状態の表示を確認する。`PARITY_CONTROLLER_SESSION_ID` に実行している制御セッションの実IDを明示する。IDが無ければ未実行として止まり、架空IDや別セッションIDで代用しない。この手順はagentの自動検出やAI起動を検証していない。終了時には専用server.stop応答とPIDの終了を保存する。

`settings_size_compare.py 出力先` は settings-size.steps / settings-height-sections.steps で実測した余白と寸法から枠を指定し、4角の存在と枠内の全セルを比較する。低い画面でタイトルが無い枠も対象とする。`MISSING_EXPECTED_BOX` を合格と扱わない。toasts の製品名 herdr / ikesu は差としてそのまま保存する。

`probe-help-detail.sh`、`probe-settings-size.sh`、`probe-name-buttons.sh` は `IKESU_PARITY_BIN` を指定して同じ操作を繰り返す。これらの観察だけでは通常検査や性能の合格を意味しない。名前欄のclear後は空欄になるため、タイトル検出が未観測を返した場合も、保存画面と実測領域を region_compare.py で確認する。

`gate-local-restore.sh` は単独起動の復元確認、ワークスペース終了確認、名前、NAVからのprefixと直接c/v、worktree拒否の比較と通常・相対性能検査を実行する。`full_frame_gate.py 出力先 手順` は全保存名について文字・幅・スタイルの全セル一致を必須とする。復元の検査は正確なsession IDを使い、欠けたIDや`--last`を使って推測しない。

`gate-copy-success.sh` はsandbox付きの通常マウス選択とyank、複数行のy/Enter、逆向き、日本語、PHONE COPYからの全画面コピー、選択なしEnterを比較し、通常・相対性能も検査する。`osc52_gate.py 出力先` は子pbcopy拒否と本物のclipboardハッシュ不変に加え、raw出力から復号した全OSC52をバイト単位で比較する。選択なし終了には `--expect-empty` を指定し、両方ともOSC52が0件であることを必須にする。

`copy-feedback-boundary.steps` と `copy_deadline_gate.py 出力先` は成功表示の期限を確認する。ptyrunの`LastSendUnixMs`と`CapturedUnixMs`で実際の送信から採取までの時間を計算する。両製品で表示中の全セルと消去後の全セルが一致し、各観測の「最後に表示された時刻」から「最初に消えた時刻」の区間にSPECの2000msが含まれることを必須にする。sleepの合計や、同じ保存名の画面だけから期限を推測しない。

`server-chrome.steps` と `server-chrome-detail.steps` は隔離serverにAPIで作ったworkspaceを表示し、サーバー接続時の通常・NAV・help・Settings・Main・タブ追加・クリック・リサイズを観察する。`--server --server-default-workspace` はAPIでworkspaceを作る前の起動状態を観察する。作成の前処理とID割当の差もそのまま保存し、似たIDへの置換をしない。これらの観察は一致検査の合格を意味しない。

サーバー接続時の見た目は単独起動と別に比較する。`gate-server-chrome.sh` はサイドバー、名前入力、タブの多数表示・ホイール・リサイズ、Main の開閉とシェル入力、コピー中の下部表示を同じ手順で検査する。`--server-reuse-initial` は隔離サーバーに既存の workspace があればその実在IDを使用し、なければ作る。準備に使ったAPI応答は `fixture-preparation.json` にそのまま保存する。初期workspace数が異なる事実はこの準備で消えないため、初期APIの同一性を達成したとは扱わない。サーバー接続には初回案内が出ないので Enter 2回は送らない。

Main の項目追加・削除・並び替えはこの段階の対象外。`main_menu_frame_gate.py` は実際の枠から項目領域を求めて双方の項目を記録し、フッター直上の位置、項目領域の外の全セル、閉じた後の全セル、実シェルへの入力を検査する。項目領域だけの相違を全画面一致と報告しない。

新規タブの初期番号は Enter でそのまま採用でき、最初の文字入力では置き換わる。既存名前の rename は追記する。この差は `server-tab-name.steps` をサーバー接続と単独起動の両方で検査する。

`gate-jobs.sh` は実APIで起動したジョブのrunning/成功/失敗/取消、ログを開いてq・通常入力・Ctrl-C、popupの幅・ホイール・終了・リサイズを検査する。`--cell-clock` はPTY出力を受けた時刻をセルの文字が変わった時刻として保存する。`jobs_age_gate.py` は実ジョブログの開始・終了時刻と、そのセルが実際に描かれた時刻から経過秒を独立に検査する。`jobs_frame_gate.py` は証明済みの経過時間の文字以外の全セルを比較する。

`jobs_log_frame_gate.py` は各製品の実ジョブログにあるID・PID・コマンド・cwd・開始時刻・stdoutを、その製品のpopup内の文字と照合する。この手順のASCIIログは折返し無しであり、別の長文・日本語ログを検証済みとは扱わない。自分のログに一致した文字だけを内容比較から外し、幅・色・属性と残りの全セルを比較する。作業中の記号は動くため、idle状態の厳格な全セル比較と、working状態のキー配送検査を分けて残す。workingの表示一致は別の実測を必要とする。

`jobs_cancel_gate.py` は共通CLI `run cancel` の実応答と実ログに記録された正確なrunner PIDを使い、カーネルへのprocess group照会で消滅を確認する。取消中は実物のdone赤・経過時間-・dotなしを比較し、消滅後は経過時間も含めて全セルをそのまま比較する。SPECの所有・SIGTERM/SIGKILL・消滅前に取消完了としない安全規則を保持する。`waitfile` は実ファイルの準備が期限内に完了しなければ、ptyrunが起動したプロセスを終了させてexit 1にする。

`agent-working-clock.steps` は実 API で working・blocked・idle を報告し、working のセル変更時刻を保存する。`agent_clock_gate.py` は実 API の成功、点字の全周期と順番、両製品の実測区間に収まる相手の中央値を検査する。アニメーションの位相だけを独立に証明した後、位置・幅・スタイル・その他の全セルを比較する。`agent_states_gate.py 状態の出力先 周期の出力先` はこの周期証拠を必須として、desktop/mobile の idle・blocked・unknown・working を比較する。

`gate-agent-cells.sh` は隔離 server の agents 一覧のあふれ・ホイール・クリック・リサイズ、複数 agent、popup 外の workspace カードを二回クリックして切り替える操作を全セルで比較する。`agent-server-overflow.steps` の最後列のドラッグは、scrollbar が無い実物での行クリックも検証する。通常検査・性能の合格はこのスクリプトだけでは証明されない。

`agent-done-focus.steps` は初期の CSI O、working→idle 後の CSI I、入力・クリック・workspace 往復を送る。raw の CSI ?1004h と採取画面を保存し、focus 通知が有効な状態でも done が残るかを確認する。親の判断により、実物の done 残留は模倣せず SPEC の「表示中かつ focus 中の viewer が見ている tab を既読にする」を保持する。この手順の差を全画面一致と扱わない。

`jobs-overflow.steps` は隔離 server に二十件の実ジョブを起動し、jobs 一覧のホイールとリサイズを観察する。実 API 応答・実ジョブ ID は保存し、観察結果の検査前は未検証とする。

`popup-copy.steps` と `copy-workspaces.steps` は `--clipboard-sandbox` を必須として比較する。popup 内、複数 workspace の選択表示・mouse release・コピー後の入力・元の workspace への復帰を保存し、`osc52_gate.py` でコピーの全バイト、sandbox の拒否、コピー内容と一致する clipboard ハッシュ変化が無いことを検査する。`full_frame_gate.py` で各画面の全セルも比較する。sandbox の拒否失敗、または変化後の実ハッシュが捕捉したコピー bytes／その末尾改行付き bytes の SHA と一致したら、コピー比較を止め、元に戻そうとせず親へ報告する。一致しない外部の変化は各比較の proof.json／sandbox-probe.json に記録し、やり直しも全体の停止もせず続行する。sandbox-probe は毎回実行する。拒否に失敗したとき、または変化後のハッシュがその比較のコピー候補のいずれかと一致したときは全体を止める。popup を開く命令と画面消去は別々に送り、画面に出すと実行順と固有IDが比較へ混ざる API 応答は runtime-json.json に保存する。

`jobs_overflow_gate.py` は各製品の実 API 応答から label の順序と正確な job ID を確認し、一覧内の座標・一行ホイール・リサイズ後の位置保持を検査する。この検査は age の全セル比較を証明しない。age・ログ・取消の共有描画回帰は `gate-agents.sh` の実ジョブ時刻・ログ照合・process group 消滅検査で別に確認する。

`gate-modifier-section-cells.sh` は prefix に続く ESC と文字の連続入力、Navigator の修飾文字を単独起動・server 接続の両方で比較する。複数 section の card スクロール・見出し保持・折畳み・下端・resize と、既存の単一 section の操作も全セル検査する。`server-section-small-end.steps` は小画面のスクロール上限と上向きの戻りを追加検査する。画面一致だけで通常テストや性能を合格扱いにしない。

`prefix-notification.steps` は通知 target が無い状態の prefix+o と後続シェル入力を比較する。実通知がある状態で target へ移動する操作の証拠にはしない。focus history は既定の prefix 割当が無いため、47種類の既定操作 matrix へ架空の割当を足さない。

`menu_cases.py 出力先` は5種類のメニューの開閉・キー・wheel・resize・共通選択を独立した隔離PTYで採取する手順を生成する。`menu_matrix_compare.py 比較出力先 手順の出力先` は全差と枠内の項目一覧を保存する collector であり、exit 0 は合格を意味しない。項目領域内だけの差も、禁止されている項目内容・順序の差なのか、対象となる選択・位置・描画の差なのかを別に判定する。閉じた後と選択後の画面は項目領域を除外しない。

`prefix_full_gate.py 比較出力先 手順の出力先` は collector の各画面の判定を必須にし、新worktree拒否だけはSPECの製品名読み替えを正確な全文と全banner属性で検査する。`gate-modifiers.sh` は修飾入力/section/メニュー修正の通常検査と相対性能を実行する。`gate-final.sh` は最終ソースでgofmt/build/vet/race-count1、狭い/広いNavigatorの背景と閉じた後の入力、新規workspace閉じる確定、共有入力・スクロールの回帰、変更されたprefix作成/終了経路と相対性能を検査する。途中で失敗したら後続は未実行として扱う。

`prefix-notification-{target,blocked}-settled.steps` は隔離起動前に `--in-app-toast` を指定し、背景paneを実APIで working→idle/blocked にしてprefix+oと後続入力を比較する。`notification_target_gate.py` はAPIから得た正確なworkspace/pane ID、入力文字列、所有serverの終了を検証する。環境変数のID表記を推測で正規化しない。製品名の異なる設定値は `herdr` / `ikesu` とそれぞれ正しく指定し、ikesuは別名binaryでも同じ隔離configを `IKESU_CONFIG` で読む。

`--cell-clock` と `prefix-notification-expiry.steps` は通知点・状態点の実PTY描画時刻を記録する。実物では開始遅延1秒（1001/1002ms）、表示期間8秒（開始999ms、終了9005ms）を観測した。時間は元のcell-clock JSONを証拠とし、検査していない時間や状態を代用しない。表示中のペインを既読にするSPEC規則は維持し、実物のdone残留は差として記録する。

`original-menu-cleared.steps` と `original-menu-routing-cleared.steps` は最初の再現操作の前に双方へ同じ端末クリアを送る。初回案内を閉じるEnterのシェル表示を揃え、外クリック/Escape後のメニュー消失、実echo出力、別pane/タブ追加へのクリックが消費されることを比較する。元の準備無しの結果も保存し、準備を入れた文字比較を全スタイル一致とは扱わない。

段階2（K8〜K14、0.2.57）は `stage2_matrix.py --out 出力先` をminiの
`src/detail` から実行する。`work/detail/ikesu-stage2` を事前にビルドし、
`work/detail/user-config.toml` を使う。`stage2_cases.py` が同じ操作と設定の組を
出力先の `procedures/` に残す。`--only 手順名...` で修正対象だけを再実行できる。
`stage2_gate.py 出力先` は選択名・モード継続・子への文字配送・pane追加数・
設定診断・1〜9の全選択先を検査する。画面全体の一致を主張するゲートではない。
台帳より実物を優先し、名前変更と閉鎖は表示中workspace、Tabと方向キーは
navigate維持という0.2.57の観察結果を固定している。
`runtime-logs.json` は観察専用一時ディレクトリのserverログだけを保存する。
相対性能は `python3 ~/bench-terrace.noindex/work/perf-lock.py sh tests/parity/stage2_perf.sh`
で実行する。基準ソースは同じGo引数でビルドする `src/stage2-baseline-70579fe`。
絶対性能はこの工程の判定対象に含めない。

段階2では親の追加指示により、miniの負荷が4以上ならP1相対検査を
linux-benchへ移せる。`ssh linux-bench` で `source ~/bench-terrace/env.sh` を実行し、
`~/bench-terrace/work/sol-stage2/{baseline,candidate}` に基準70579feのarchiveと
対象ソースを置く。両方を同じGo・同じ引数でlinux/amd64へビルドする。

```sh
source ~/bench-terrace/env.sh
root="$HOME/bench-terrace/work/sol-stage2"
(cd "$root/baseline" && go build -o "$root/ikesu-baseline-70579fe" ./cmd/ikesu)
cd "$root/candidate"
go build -o "$root/ikesu-stage2" ./cmd/ikesu
IKESU_PERF_BIN="$root/ikesu-stage2" IKESU_PERF_BASELINE_BIN="$root/ikesu-baseline-70579fe" \
  IKESU_PERF_OUT="$root/perf-relative.md" \
  python3 "$HOME/bench-terrace/work/perf-lock.py" \
  go test -count=1 -tags perf ./tests/perf -run '^TestRelative$' -timeout 30m
```

ubuntuではP1絶対値を判定しない。失敗した計測も保存し、閾値を変えたり、
最大RSSの判定を中央値へ置き換えたりしない。

段階2のレビュー再現は `stage2_matrix.py --out <出力先> --only review-conflict-prefix review-conflict-prefix-reverse review-conflict-direct review-conflict-direct-reverse review-slash-base review-slash-symbol review-digit-base review-digit-symbol user-all-numbers` で実行する。比較器も `stage2_gate.py <出力先> --only <同じ9手順名>` で部分実行できる。全件実行時には `--only` を付けない。

記号の競合に見える2割当は、実物0.2.57が無診断で両方をhelpに表示し、通常の記号入力とKitty入力ではhelpが勝つ。記述順も反転して検査する。これは実物を正とする親の判断により維持する。基底slash/数字とShift後の記号の指定は別々に観察し、Kittyの代替文字の有無・記号そのものの3入力を検査する。基底指定は基底/代替付き入力で成功、記号指定は代替付き/記号入力で成功することを必須にする。`user-all-numbers` は設定を変更せず9workspaceを作り、cmd+1〜9それぞれの選択先名を期待値と照合する（両製品の無操作が一致しただけでは成功しない）。

全番号の観察では各cmd+番号の直前にもセルを保存する。1番の前は9番、2〜9番の前は直前番号へ明示的に移動し、比較器は押す番号とは異なる期待名から始まること、押した後の期待名、選択名が変化したことの3条件を各番号で検査する。最初から1番を表示したままcmd+1を送る手順では、そのキーが無反応でも成功するため受け入れない。

`spawn-follow-actions.steps` は店長の ctrl+t 設定で、キー・+ボタン・OSC7後の縦分割・横分割・prefix+g・メニュー分割を実行する。
`directory_evidence.py` が各操作後の実シェルで継承された絶対cwdを記録し、`spawn_follow_gate.py 出力先` が全6件のcwdと保存画面を検査する。サーバー接続と単独起動を別々に流す。
`workspace-follow-name.steps` / `workspace-repository-name.steps` / `workspace-custom-name.steps` は、自動名の先頭shellへの追従、checkout名、手動名の保持を実API応答と画面に保存する。`workspace_name_gate.py 出力先 focus|repository|custom` で検査する。
`directory-handoff.steps` はrunnerが隔離した両製品のサーバーだけをlive-handoffし、名前と作成先を記録する。`directory_handoff.py` はrunner所有のsocket以外を拒否する。
`observe.py --pixel-mouse --cell-width 8 --cell-height 16` は実際のpixelモード交渉を可能にする。宣言だけでpixel検査済みとしない。raw出力の1016hと送信形式を確認する。
`tab-drag-release.steps` はmotionなしreleaseと連続down/motion/up、`tab-drag-overflow.steps` は5個の長いタブの比較手順。実物の表示範囲が違えば同じ座標が同じタブを指すとは扱わない。
`observe.py` の `saved-json.json` は所有サーバーの終了後に保存した実sessionも含む。
`import_directory_proof.py --snapshot <herdr/saved-json.json> --binary <ikesu> --ptyrun <ptyrun> --config-file <店長設定> --out <出力先>` は、実物から保存したshellだけの2スペース（自動名alpha・手動名chosen）のsessionを変更せず取り込み、cd後の自動名・手動名・新規タブのcwdを実サーバーと接続画面で検査する。保存元の一時ディレクトリが既存なら上書きせず停止する。
`spawn-follow-context.steps` と `spawn_follow_gate.py 出力先 context` は実Git worktree内と、別スペースをクリックした直後のタブ・分割の作成先を検査する。
`foreground-directory.steps` と `foreground_directory_gate.py 出力先` はshellのbetaから前面の実Pythonプロセスだけをalphaへ移して新規タブを作り、そのプロセスをbetaへ移した後に分割する。継承した絶対cwdとAPI応答を検査し、スペース名は前面プロセスでなく先頭shellのbetaをsidebar・APIとも保つことを確認する。
`tab-drag-two-four.steps` と `tab_drag_order_gate.py 出力先 server|local` は2個・4個のタブの全順序、バー外へのrelease/motion、クリックとの区別、pixel形式の挿入印を検査する。herdr 0.2.57は接続時と単独起動でバー外motionの扱いが異なるため、期待値を起動形ごとに固定する。単独起動で末尾の印を残す既存の改善は保持する。
`tab-drag-five-overflow.steps` と `tab_drag_overflow_gate.py 出力先` は90列に5個の長いタブを置き、同じ見えているAからBの右半分へドラッグする。`socket_action.py tab-list` の実応答で非表示のタブを含む5個すべてのID・順序・選択を確認する。矢印へのドロップは行わない。
`mouse-negative.steps` と `mouse_negative_gate.py 出力先` はraw SGRの負座標と正の画面外座標を送る。`mouse_report_capture.py` は実端末で1002/1006を有効化する状態と無効な状態を実行し、受信した生バイトを記録する。通常キーの保持、マウス報告の文字漏れがないこと、有効な位置へ戻るまでタブのドラッグが続くことを実物と比較する。server/localをそれぞれcell/pixelで実行する。

段階7（コピーのK23〜K30）は `stage7_cases.py` で共通手順を生成し、
`sh tests/parity/stage7_observe.sh 出力先` をminiの同期先で実行する。
店長設定・herdr 0.2.57・専用server・pasteboard sandboxを使い、
末尾でSSH環境変数を外したローカルfallbackも同じsandbox内で観測する。
第2引数を空文字にすると `--no-session` の比較になる。
`stage7_measure.py 出力先` は保存セルの文字・幅・色・属性の差を座標付きで保存し、
先頭行・検索欄・OSC52の文字列も抽出する。比較する領域はペイン本文とコピー操作欄で、
タブ・ステータス・ペイン名は判定に含めない。動作中の自動スクロールは取得時刻も読み、
静止画の差だけで速度や操作全体の一致としない。
`k29-resize` の実物がsidebar表示中の縮小で異常終了した結果は成功へ置換せず保存し、
`k29-folded` でsidebarを折り畳んだ同寸法の縮小、`k29-width` で幅のみの変更を追加確認する。
`gate-stage7.sh 出力先` はminiでgofmt・vet・通常test・raceを非キャッシュで実行する。
miniの負荷4以上で許可されたLinux比較は、70579feのarchiveを
linux-benchの `~/bench-terrace/work/stage7-baseline-70579fe`、対象を
`~/bench-terrace/work/stage7-src` に同期した上で、
`python3 ~/bench-terrace/work/perf-lock.py sh tests/parity/stage7_perf.sh` として実行する。
基準と対象は同じGoとビルド引数でビルドし、P1の相対値だけを判定する。
ローカルpasteboardへの実書込み成功はsandbox観察では未検証のまま残す。

`k28-immediate-{up,down}-{one,two}.steps` は枠外へのmotion直後にreleaseし、
定期スクロールが進む前の距離依存の即時移動を上下1セル/2セルで比較する。
`k28-boundaries.steps` は120行の履歴を端まで選択してから上下の到達位置とコピー全文を比較する。
`k28-timing.steps` の速度は保存時刻と移動行数を使って比較する。許容する行差は、
観測した33ms/行の参照側の位相1行とikesuの既存50ms更新周期から算出し、
動作中のセル差そのものは消さずに証拠に残す。

段階6a（A34〜A43、0.2.57）は `stage6a_matrix.py --out <証拠先>` をminiの
`src/stage6a`で実行する。事前に同じソースを `work/detail/ikesu-stage6a` へビルドする。
`stage6a_cases.py` が全手順を保存し、matrixは店長のctrl+t・80% popup・tab bar・
tokyo-night/custom設定を読む。全比較でclipboard sandboxと隔離serverを使用する。
`stage6a_action.py` はobserve.pyが作った一時socketだけに接続し、worktreeの作成・
削除確認・group閉鎖にはそのHOME内で新設したGitリポジトリだけを使用する。
固定待機時間だけでGit準備完了とみなさず、操作完了ファイルを待ってから画面を開く。
通知の状態報告には実行中Codexの証明済みIDを `PARITY_CONTROLLER_SESSION_ID` で渡す。
`stage6a_size_child.py` はpopupの実PTY寸法をファイルに記録する。

`stage6a_gate.py <証拠先>` はAPIエラー、popup内のEscと後続文字の全受信bytes、
最小寸法、狭幅入力とクリック、menu末尾、worktree検索・エラー保持・削除説明・
group閉鎖範囲を検査する。menuは全セル・色・属性も比較する。その他の画面は
指定した文言と座標の検査であり、画面全体の全セル一致とは扱わない。
A40の `notification.show` は実物が12列×3行（本文なし）/4行（本文あり）を返す。
親の判断に従い、同名APIとviewerへの配送を実装した。再検証では
`stage6a_matrix.py --cell-clock --out <証拠先>` と
`stage6a_notification_gate.py <証拠先>` を実行する。A40のゲートは明示通知の
全セル・色・属性、4隅の位置指定、空白除去、本文なし/あり、空タイトル拒否、
表示中のbusy、ターゲットのない通知をクリックしても消えない動作、期限切れ、
期限切れ後の再表示と背景通知の移動先を検査する。寿命の差は既存描画tick以内で比較する。
背景通知の本文が空なら「workspace名 · 実pane番号」を表示し、実IDだけを記録付きで
正規化して全セルを比較する。パーサー固有のエラー文章は一致対象にせず、型・列挙値の
拒否とinvalid_requestを比較する。空タイトルのエラー文章は同一であることを検査する。

`--toast-delivery off` / `--toast-delivery terminal` で通知設定を追加比較できる。
`stage6a_headless_notification.py <binary> <herdr|ikesu> <証拠先> [--delivery off|terminal|system]`
は新設一時HOMEの実serverにだけ接続し、表示clientなしの返り値と正常終了を保存する。
音は再生しない。通知の明示要求ではsound=none、観察環境では既存の音抑止を維持する。

`sh tests/parity/stage6a_checks.sh <証拠先>` はminiでgofmt・build・vet・通常test・raceを保存する。
相対P1は基準70579feを `src/stage6a-baseline-70579fe` に置き、
`python3 ~/bench-terrace.noindex/work/perf-lock.py sh tests/parity/stage6a_perf.sh`
で同じGo・同じ引数の2ビルドを交互に各5回検査する。絶対P1はこの段階の判定対象外。

A41のクリック検査は `name-click-probe.steps` に20/30/40/56列×4点を保存する。
実物は低い画面で内容を描かなくても保存ボタンのクリック範囲を保持し、
枠内空白と枠外のクリックは無視する。`stage6a_gate.py --only name-probe` は
16条件で開いている枠の有無を判定する。見た目が空だからクリック不能とは推測しない。

## 段階6aのレビュー修正4件

miniで `python3 tests/parity/stage6a_fix1.py --ikesu /absolute/fixed/ikesu --out /absolute/evidence` を実行する。
既存observe.pyの隔離server・実接続client・clipboard sandboxを使い、herdr 0.2.57と同一入力を送る。
端末識別10条件（kittyとtmuxの併用を含む）、OSC 9/99とtmuxパススルーの全バイト、1秒のAPI連続要求制限、制御文字と80/240文字制限を検査する。
文字数は画面の切れではなく端末通知の完全なバイト列で比較する。候補1/2/3/13件のworktree枠は検索前後の寸法、末尾の選択と実クリック後のcheckoutを検査する。
成功結果はfix1-gate.json。収集終了だけでは合格としない。GoのTestStage6aFix系が書込み失敗と非成功時刻の保持も検査する。

段階5（タブバー・pane枠・下部、A27〜A33）の0.2.57比較は mini の
`src/stage5` で `sh tests/parity/stage5_observe.sh <出力先>` を実行する。
店長設定を基準に、マウス無効・枠なし・モバイル切替なしの条件だけを分ける。
生成した `.steps` と `.toml` は出力先の `procedures/` に残る。
`python3 tests/parity/stage5_gate.py <出力先>` は対象領域の全セルと
実シェルのPTY幅、最後のスペースの閉鎖応答・新しいホームを検査する。
対象外領域や未実行の操作を一致扱いにしない。

空画面（A32）は親の追加判断に従い、最後のスペースを閉じた後のホーム再作成を
APIと通常UIで確認する。APIの閉鎖は `--close-workspace-fixture` により、
消えるシェルのプロセスグループの外から行い、実応答と新しいpaneのcwdを保存する。
`--saved-session-fixture` は指定した実保存形式の文書を隔離領域に置いて起動する。
0件の保存データからの起動と、初期workspaceを作らず接続する起動も採取する。
`--no-session` は保存状態を復元せず初期シェルを作る。0件画面が実物で到達できなければ作らない。

部分COPY（A33）の表示とクリックは単独起動で比較する。サーバー接続の実物では
同じSGRクリックが通常幅でもCOPYを開かないため、単独起動の成功と区別して記録する。
`stage5-narrow-click.steps` は部分幅と通常幅のクリックを切り分ける追加手順。
既存のタブ状態の優先順位は変更しない。

`sh tests/parity/stage5_gate.sh <ログ出力先>` はminiでgofmt・vet・通常test・raceを行う。
miniの負荷が4以上のときに認められたlinux-benchでの相対P1は、
`~/bench-terrace/env.sh` を読み、基準70579feのarchiveを `<ルート>/baseline`、
候補ソースを `<ルート>/candidate` に置いて
`sh tests/parity/stage5_perf.sh <ルート>` を実行する。
両方を同じGoと引数でビルドし、固定の `perf-lock.py` 経由で既存の `TestRelative` を実行する。
絶対P1はこの段階の判定に含めない。

段階6bのFIX-1は `stage6b_fix_cases.py 出力先` で手順を生成し、
`stage6b_observe.sh 観察先 出力先/fix1-fold.steps 出力先/fix1-keys.steps` をminiで実行する。
`PARITY_CONTROLLER_SESSION_ID` に制御中の実セッションIDを設定する。
`stage6b_fix_gate.py 観察先` は折り畳みからの検索・状態条件・解除時の記号と行数、
実APIで取得した選択後のペインID、通常/検索中/修飾キー付きの選択先を数値・文字で検査する。
`stage6b_clipboard_session.swift` と `stage6b_ssh_clipboard_probe.py` の直接起動も、
入口と同じminiホスト名・GUIユーザー・GUIセッション確認に通るまでpasteboardへアクセスしない。
メインMacの拒否検査は引数なしの直接実行でSTOPとなることを確認し、miniの成功検査は
既存の全形式保存・復元のラッパー内で実施する。元pasteboardのデータは回収・公開しない。


## ikesu独自の左右サイドバー（right-sidebar）

miniの同期済みチェックアウトで `sh tests/parity/gate-sidebar.sh <ログ出力先> <70579feのgit-archive.tar>` を実行する。
`IKESU_PARITY_HERDR` と `IKESU_PARITY_PTYRUN` で配布用herdrバイナリとptyrunの絶対パスを指定できる。
既定は `~/bench-terrace.noindex/work/herdr-0.2.24` と `work/ptyrun-parity-cells`。
稼働中のherdrではなく隔離実行用バイナリを使い、音とクリップボードは隔離する。
この入口はgofmt・build・vet・全通常テスト・race・VT検査を実行し、
既存のsidebar-controls/width/collapsed/dragおよびmobile-layoutの操作観察を保持する。
意図して変えた左の4セル縮小のセル比較だけを、サーバー経由/単独起動の左右3×3・18画面と
カーネルPTY寸法の `right_sidebar_gate.py` に置き換える。
`sidebar-collapsed` のmobile/mobile-escape見出しは従来の60×2セル比較を残し、差異があれば失敗する。
最後に `right_sidebar_perf.py` がminiの負荷4未満ならmini、4以上ならlinux-benchを選び、
共有perf-lock経由で同じGo・`-trimpath -ldflags='-s -w'` の基準と候補を交互に各5回測る。
相対P1の合否と全測定値は出力先のperf/に保存する。未実行を合格として扱わない。

右へ移したボタンのクリック座標と左の3状態切替は、`right-sidebar-controls.steps` / `right-sidebar-width.steps` を `observe.py --ikesu-steps` でikesuだけへ送る。参照側の既存入力は変更せず、両者の実際に使ったstepsを保存する。対象の操作を削除せず、新しい配置で同じ操作を観察する。

ikesu用の5つの `right-*.steps` は、初回案内を通常のEnter入力で閉じてから観察する。参照側はobserve.pyの従来の起動手順を保持する。案内を残したまま観察するとキー入力が案内へ渡るため、状態切替やクリックの成功証拠にならない。

## 保存済みSSH先の判断待ち取得

`mac_dialog_machine_get.mjs` はNodeの実試験で、SSH先の隔離HOMEへ実サーバーを起動し、
保存済みマシンのID・ラベルによる `decision get --machine` と直接取得の出力一致、
接続できない先の非0終了を確認する。SSH先には既にビルドしたikesuとPython 3が必要。
稼働中のサーバー・設定・セッションには触れず、試験サーバーは正常停止する。

```sh
IKESU_TEST_SSH_HOST=mini \
IKESU_TEST_REMOTE_BIN=/absolute/path/on/mini/ikesu \
IKESU_TEST_LOCAL_BIN=/absolute/path/to/current/ikesu \
node --test tests/parity/mac_dialog_machine_get.mjs
```

再接続時の既決回収・照会失敗時の保持は、Macパネルの
`test/reconnect-real-server.test.mjs` で実サーバーへ別のクライアントから回答・取消して検査する。
`MAC_DIALOG_TEST_IKESU` に検査する実ikesuの絶対パスを指定する。
