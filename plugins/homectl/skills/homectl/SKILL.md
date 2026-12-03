---
name: homectl
description: ユーザーの部屋のエアコンを homectl (Raspberry Pi 経由の ECHONET Lite) で確認・操作する。「エアコンをつけて/消して」「冷房 26 度に」「今の室温は?」などと頼まれたときに使う。
---

# homectl

部屋の Raspberry Pi が LAN 内の家電を ECHONET Lite で操作する。別のホスト (VPS など) に置いた `homectl` コマンドが Tailscale 越しに Pi へ SSH して実行する (https://github.com/gw31415/homectl)。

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

## 注意

- ユーザーが頼んだ操作だけをする。頼まれていないのに電源を切ったり、モードを変えたりしない。
- 「暑い」「寒い」だけなら、まず `status` を見て、何をするか一言確認してから変える。
- `homectl: … から応答がない` や `エアコンが見つからない` が出たら、エアコンか Pi が LAN から外れている。ユーザーに伝えて止める。何度も実行しない。
- `ssh: …` で失敗したら、Pi が Tailscale に出ていない。ユーザーに伝えて止める。
