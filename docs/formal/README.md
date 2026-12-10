# 形式検証（TLA+）

ikesu の中で、順番やタイミングで壊れやすい部分を TLA+ で書き、TLC で全部の状態を調べる。

```
scripts/tlc.sh                 # docs/formal の全ての .cfg を調べる
scripts/tlc.sh docs/formal/relay-slots/new-two-phones.cfg
```

- `scripts/tlc.sh` は tla2tools 1.8.0 を取得し、sha256 を確かめてから使う。Java 11 以上が必要。
- 各 `.cfg` の `\* Expected:` の行に、期待する結果（`no error` か `VIOLATED`）を書く。TLC の結果がこの行と違うと失敗する。直して違反が消えたら、`.cfg` の期待も直す。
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
