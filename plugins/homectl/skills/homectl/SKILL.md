---
name: homectl
description: ユーザーの部屋のエアコン (ECHONET Lite) と Philips Hue 電球 (Bluetooth) を homectl (Raspberry Pi 経由) で確認・操作する。「エアコンをつけて/消して」「冷房 26 度に」「今の室温は?」「電気を消して」「明るさ 30% に」などと頼まれたときに使う。
---

# homectl

部屋の Raspberry Pi がエアコンを ECHONET Lite で、Hue 電球を Bluetooth で操作する。別のホスト (VPS など) に置いた `homectl` コマンドが Tailscale 越しに Pi へ SSH して実行する (https://github.com/gw31415/homectl)。

## 呼び方

- `homectl` が入っているホストのシェルを使えるならそのまま実行する。
- 使えない (Claude.ai など) ときは、そのホストにつながる MCP (dev-session-mcp など) で実行する。dev-session-mcp なら **host-network** プロファイルを指定する (isolated では名前解決できない)。
- どのホストに `homectl` があるか分からなければ、ユーザーに聞く。

## エアコン

| やりたいこと | コマンド |
|---|---|
| 状態を見る | `homectl ac status` |
| つける | `homectl ac on` (前回のモード・温度のまま) |
| モードや温度を決めてつける | `homectl ac on --mode cool --temp 26` |
| 消す | `homectl ac off` |
| 電源はそのまま変える | `homectl ac set --temp 25` / `--mode heat` / `--fan auto` |

- `--mode`: `auto` `cool` `heat` `dry` `fan`
- `--temp`: 16–30 (℃、整数)
- `--fan`: `auto` または `1`–`8`

どのコマンドも、最後に操作後の状態を JSON で 1 行出す:

```json
{"ip": "192.168.x.x", "power": "on", "mode": "heat", "target_temp": 24, "fan": "auto", "room_temp": 25, "outdoor_temp": 12}
```

`room_temp` は室温、`outdoor_temp` は外気温。ユーザーにはこの JSON を貼らず、要点を文章で伝える。

## Hue 電球

| やりたいこと | コマンド |
|---|---|
| 状態を見る | `homectl hue status` |
| つける / 消す | `homectl hue on` / `homectl hue off` |
| 明るさを決めてつける | `homectl hue on --brightness 30` (1–100 %) |
| 電源はそのまま変える | `homectl hue set --brightness 80` / `--ct 370` |
| 近くの電球を探す | `homectl hue discover` |

- 名前を付けない (`homectl hue off`) と設定にある電球すべて。1 つだけなら `homectl hue off desk` のように名前を付ける。名前は `status` の `name` で分かる。
- `--ct` は色温度 (mired、153–500、小さいほど青白い)。白色だけの電球 (`ct` が null) では使えない。
- 電球ごとに 1 行 JSON を出す: `{"name": "desk", "power": "on", "brightness": 50, "ct": null, ...}`。
- 1 回 5–20 秒かかる。

## 注意

- ユーザーが頼んだ操作だけをする。頼まれていないのに電源を切ったり、モードを変えたりしない。
- 「暑い」「寒い」だけなら、まず `status` を見て、何をするか一言確認してから変える。
- `homectl: … から応答がない` や `エアコンが見つからない` が出たら、エアコンか Pi が LAN から外れている。ユーザーに伝えて止める。何度も実行しない。
- `Hue 電球 … が見つからない` が出たら、電球の電源 (壁スイッチ) が切れている可能性が高い。ユーザーに伝えて止める。
- `ssh: …` で失敗したら、Pi が Tailscale に出ていない。ユーザーに伝えて止める。

## ニトリの照明 (Smart Life / Tuya)

Smart Life アプリ (Tuya) の照明を LAN 内で操作する。1 回 10–20 秒かかる。`Connection reset` などで失敗したら 1 回だけやり直し、それでも失敗したらユーザーに伝えて止める。

| やりたいこと | コマンド |
|---|---|
| 状態を見る | `homectl light status` |
| つける / 消す | `homectl light on` / `homectl light off` |
| 明るさ・色を変える | `homectl light set --brightness 60 --color-temp 30` (どちらも %、色温度は 0 が電球色) |

`照明の設定がない` と出たら、Pi の設定ファイルに照明の id と local_key がまだない。ユーザーに伝える。
