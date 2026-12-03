# homectl

Raspberry Pi から LAN 内の家電を標準プロトコルで操作し、Claude から呼べるようにする。いまはエアコン (ECHONET Lite) に対応。赤外線もクラウド API も使わない。

```mermaid
flowchart LR
    C[Claude.ai] -->|dev-session-mcp| V[VPS<br/>homectl]
    V -->|SSH / Tailscale<br/>homectl 専用の鍵| P[Raspberry Pi<br/>homectl-ssh → homectl]
    P -->|ECHONET Lite<br/>UDP 3610| A[エアコン]
```

## しくみ

| 部分 | やること |
|---|---|
| Pi `homectl` | ECHONET Lite で家電の状態を読み、設定する。Python の標準ライブラリだけで動く |
| Pi `homectl-ssh` | `authorized_keys` の `command=` から呼ぶ。`homectl ac …` と `homectl discover` だけを通す。シェルは通さない |
| VPS `homectl` | Pi に SSH して引数を渡すだけ |
| スキル `homectl` | Claude にエアコンの確認・操作のしかたを教える |

エアコンの IP は最初に見つけたときに `~/.config/homectl/homectl.json` に覚え、応答がなくなったらマルチキャストで探し直す。

## 使い方 (Pi 上)

```sh
homectl ac status
homectl ac on --mode cool --temp 26     # --mode auto|cool|heat|dry|fan, --temp 16-30, --fan auto|1-8
homectl ac set --temp 25                 # 電源はそのまま
homectl ac off
homectl discover                         # LAN 上の ECHONET Lite 機器
```

どれも最後に状態を JSON で 1 行出す。

## 対応機器

ECHONET Lite の家庭用エアコン (クラス 0x0130) なら動くはず。確かめたのは Panasonic エオリア (無線 LAN 内蔵) だけ。

## セットアップ

### 1. Pi

Pi とエアコンが同じ LAN にいること。UDP 3610 (マルチキャスト 224.0.23.0) が通ること。

```sh
sudo install -m755 pi/homectl pi/homectl-ssh /usr/local/bin/
homectl discover      # エアコン (0130xx) が出れば OK
homectl ac status
```

### 2. VPS

```sh
ssh-keygen -t ed25519 -N "" -C homectl@vps -f ~/.ssh/homectl_ed25519
ssh-keyscan -t ed25519 <Pi の tailnet 名> > ~/.ssh/known_hosts.homectl
sudo install -m755 vps/homectl /usr/local/bin/
sudo install -D -m644 vps/homectl-vps.conf.example /etc/homectl/homectl-vps.conf   # Pi の名前・ユーザー・鍵
```

Pi の `~/.ssh/authorized_keys` に:

```
restrict,command="/usr/local/bin/homectl-ssh" ssh-ed25519 AAAA... homectl@vps
```

dev-session-mcp からは **host-network** プロファイルで `homectl` を実行する。

### 3. Claude から使う (任意)

このリポジトリは Claude のプラグインのマーケットプレイスになっている。スキル `homectl` が入る。

- **Claude.ai**: Customize > Plugins > Add > Add marketplace に `gw31415/homectl` を入れて、`homectl` を入れる。
- **Claude Code だけ**: `/plugin marketplace add gw31415/homectl` → `/plugin install homectl@homectl`

## 設定

環境ごとの値 (ホスト名・ユーザー・鍵の場所・機器の IP) はコードに書かず、VPS の `/etc/homectl/homectl-vps.conf` と Pi の `~/.config/homectl/homectl.json` に置く。
