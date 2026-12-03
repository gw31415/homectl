# homectl

Raspberry Pi から LAN 内の家電を標準プロトコルで操作し、Claude から呼べるようにする。いまはエアコン (ECHONET Lite) と Philips Hue の Bluetooth 電球 (ブリッジなし、BLE で直接) に対応。赤外線もクラウド API も使わない。

```mermaid
flowchart LR
    C[Claude.ai] -->|dev-session-mcp| V[VPS<br/>homectl]
    V -->|SSH / Tailscale<br/>homectl 専用の鍵| P[Raspberry Pi<br/>homectl-ssh → homectl]
    P -->|ECHONET Lite<br/>UDP 3610| A[エアコン]
    P -->|Bluetooth LE| H[Hue 電球]
```

## しくみ

| 部分 | やること |
|---|---|
| Pi `homectl` | ECHONET Lite で家電の状態を読み、設定する。Python の標準ライブラリだけで動く |
| Pi `homectl-hue` | Hue 電球を BLE で操作する。[HueBLE](https://pypi.org/project/HueBLE) を入れた venv の python で `homectl hue …` から呼ばれる |
| Pi `homectl-ssh` | `authorized_keys` の `command=` から呼ぶ。`homectl ac …` / `hue …` / `discover` だけを通す。シェルは通さない |
| VPS `homectl` | Pi に SSH して引数を渡すだけ |
| スキル `homectl` | Claude にエアコンと照明の確認・操作のしかたを教える |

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

## Philips Hue (Bluetooth)

Bluetooth 対応の Hue 電球を、ブリッジも Zigbee ドングルも使わずに Pi 内蔵の Bluetooth で操作する。

```sh
homectl hue discover                          # 近くの Hue 電球 (10 秒)
homectl hue status                            # 設定にある電球すべて
homectl hue on desk --brightness 60           # 名前を付けると 1 つだけ。明るさ 1-100
homectl hue set desk --ct 370                 # 色温度 (mired, 153-500)。対応する電球だけ
homectl hue off
```

電球ごとに 1 行、`{"name", "address", "model", "power", "brightness", "ct"}` の JSON を出す。接続は毎回つないで切る (2 回目以降は 2 秒ほど)。

- 最初の接続でペアリングする。電球がペアリングを受け付けるのは、工場出荷状態か、Hue アプリで「検出可能」にしたときだけ。リセットすると Bluetooth アドレスが変わる。
- ペアリングは BlueZ に残るので、2 回目からは何もしなくてよい。
- Pi が接続しているあいだは、スマホの Hue アプリからはつながらないことがある。
- 確かめたのは Hue white (LWA002) だけ。

## 対応機器

- エアコン: ECHONET Lite の家庭用エアコン (クラス 0x0130) なら動くはず。確かめたのは Panasonic エオリア (無線 LAN 内蔵) だけ。
- 照明: Bluetooth 対応の Philips Hue。確かめたのは Hue white (LWA002) だけ。

## セットアップ

### 1. Pi

Pi とエアコンが同じ LAN にいること。UDP 3610 (マルチキャスト 224.0.23.0) が通ること。

```sh
sudo install -m755 pi/homectl pi/homectl-ssh /usr/local/bin/
homectl discover      # エアコン (0130xx) が出れば OK
homectl ac status
```

Hue を使うなら、Bluetooth を有効にして HueBLE の venv を作る (Pi Zero W でも 2 分ほど、コンパイル不要)。

```sh
sudo rfkill unblock bluetooth && bluetoothctl power on
python3 -m venv ~/.local/share/homectl/hue-venv
~/.local/share/homectl/hue-venv/bin/pip install HueBLE
sudo install -m755 pi/homectl-hue /usr/local/bin/
homectl hue discover
```

見つけたアドレスに名前を付けて `~/.config/homectl/homectl.json` に書く (venv が別の場所なら `"python"` で指す):

```json
{"hue": {"lights": {"desk": "XX:XX:XX:XX:XX:XX"}}}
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

環境ごとの値 (ホスト名・ユーザー・鍵の場所・機器の IP・Hue 電球のアドレス) はコードに書かず、VPS の `/etc/homectl/homectl-vps.conf` と Pi の `~/.config/homectl/homectl.json` に置く。
