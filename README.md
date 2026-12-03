# homectl

Raspberry Pi から LAN 内の家電を標準プロトコルで操作し、Claude から呼べるようにする。いまはエアコン (ECHONET Lite) と Philips Hue の Bluetooth 電球 (ブリッジなし、BLE で直接) に対応。ニトリ「ネクト」など Smart Life (Tuya) の Wi-Fi 照明にも対応。赤外線もクラウド API も使わない。

```mermaid
flowchart LR
    C[Claude.ai] -->|dev-session-mcp| V[VPS<br/>homectl]
    I[iPhone<br/>ホームアプリ・Siri] -->|HomeKit<br/>LAN| P
    V -->|SSH / Tailscale<br/>homectl 専用の鍵| P[Raspberry Pi<br/>homectl-ssh → homectl]
    P -->|ECHONET Lite<br/>UDP 3610| A[エアコン]
    P -->|Bluetooth LE| H[Hue 電球]
    P -.->|Tuya ローカル<br/>TCP 6668| L["Wi-Fi 照明 (Tuya)"]
```

## しくみ

| 部分 | やること |
|---|---|
| Pi `homectl` | ECHONET Lite で家電の状態を読み、設定する。Python の標準ライブラリだけで動く |
| Pi `homectl-hue` | Hue 電球を BLE で操作する。[HueBLE](https://pypi.org/project/HueBLE) を入れた venv の python で `homectl hue …` から呼ばれる |
| Pi `homectl-homekit` | HomeKit ブリッジとして常駐し、Apple の「ホーム」から家電を操作できるようにする ([HAP-python](https://github.com/ikalchev/HAP-python))。下の「Apple のホーム」 |
| Pi `homectl-ssh` | `authorized_keys` の `command=` から呼ぶ。`homectl ac …` / `hue …` / `light …` / `discover` だけを通す。シェルは通さない |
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

## Smart Life (Tuya) の照明

Smart Life アプリ (Tuya) で操作できる Wi-Fi 照明を、LAN 内で直接操作する。ニトリ「スマート LED シーリングライト ネクト」(プロトコル 3.3) で確かめた。3.4 は偽の機器でしか試していない。

```sh
homectl light discover                              # Tuya 機器のブロードキャストを 15 秒聞く (id と版が分かる)
homectl light status
homectl light on --brightness 80 --color-temp 20    # 明るさ 1-100、色温度 0 (電球色) - 100 (昼光色)
homectl light off
```

- プロトコル 3.3 / 3.4 に対応。3.5 は未対応。暗号 (AES) も標準ライブラリだけで書いてある。
- 操作には機器の **device id** と **local_key** が要る。local_key は Tuya のクラウドにしかないので、一度だけ取り出す。アプリで機器を登録し直すと local_key は変わる。
  - `vps/homectl-tuya-keys` (VPS や PC で。`pip install tuya-device-sharing-sdk cryptography` が要る): Home Assistant の Tuya 連携と同じ QR ログインを使う。Smart Life アプリの「ユーザーコード」を渡し、出てきた QR をアプリで読むと、照明の id と local_key をファイルに書く (表示はしない)。
    ```sh
    homectl-tuya-keys <ユーザーコード> --out light.json
    homectl light configure < light.json     # Pi で。VPS からなら: homectl light configure < light.json
    rm light.json
    ```
  - または [tinytuya](https://github.com/jasonacox/tinytuya) の `python -m tinytuya wizard` (Tuya IoT Platform の開発者アカウントが要る)。
- 設定 (`~/.config/homectl/homectl.json`、権限 600)。`light configure` が書く。IP を省くと最初の操作のときに LAN で探して覚える:

```json
{
  "light": {
    "ip": "192.168.0.20",
    "id": "<device id>",
    "key": "<local_key>",
    "version": "3.3"
  }
}
```

DP (データポイント) は Tuya の照明 (カテゴリ `dj`) の標準 (20 電源 / 21 モード / 22 明るさ 10–1000 / 23 色温度 0–1000) を使う。機種で違うときは `"dps": {"power": "1", "mode": "2", "brightness": "3", "color_temp": "4"}` と `"range": {"brightness": [25, 255], "color_temp": [0, 255]}` で上書きする。`homectl light status` の `raw` に機器の生の DP が出るので、それを見て決める。

## Apple のホーム (HomeKit)

`homectl-homekit` を Pi で常駐させると、HomeKit ブリッジ「homectl」としてホームアプリに出る。iPhone と Pi が同じ LAN にいれば操作でき、ホームハブ (HomePod / Apple TV) があれば外出先やオートメーションからも使える。

| 家電 | ホームでの見え方 |
|---|---|
| エアコン | サーモスタット。オフ / 暖房 / 冷房 / 自動、設定温度 16–30 ℃、室温。除湿は「冷房」、送風は「自動」として見える |
| Tuya の照明 | 電球。オン・オフ、明るさ、色温度 (電球色 約 2700K – 昼光色 約 6500K) |
| Hue 電球 | 電球。オン・オフ、明るさ (設定の `hue.lights` ごと) |

- 設定にある家電だけを出す (エアコンは LAN で見つかったときだけ)。
- ホームからの操作はすぐ受け付けて、裏で順に送る。スライダーで続けて動かしたときは最後の値だけ送る。Hue は 1 回数秒かかる。
- ホーム以外 (CLI・VPS・メーカーのアプリ) での変更は、定期的に読んで映す。既定はエアコンと照明 60 秒、Hue 600 秒 (Bluetooth をつなぐあいだスマホの Hue アプリが使えなくなるので長め)。
- 毎回 Python を起動しないので、`homectl` コマンドより速い。ECHONET Lite のポートや Hue の接続は CLI と取り合わないようにしてある。

入れかた (Raspberry Pi OS / Debian。重い依存は apt から入れるので Pi Zero でもコンパイルは要らない):

```sh
sudo apt install python3-cryptography python3-orjson python3-zeroconf python3-h11 python3-bleak
python3 -m venv --system-site-packages ~/.local/share/homectl/homekit-venv
~/.local/share/homectl/homekit-venv/bin/pip install HAP-python HueBLE
sudo install -m755 pi/homectl pi/homectl-homekit /usr/local/bin/
sudo install -m644 pi/homectl-homekit@.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now homectl-homekit@$USER
journalctl -u homectl-homekit@$USER | grep コード     # ペアリングのコード (xxx-xx-xxx)
```

ホームアプリの「+」→「アクセサリを追加」→「その他のオプション」で「homectl」を選び、上のコードを入れる。

- ペアリングの情報は `~/.local/share/homectl/homekit.state` (権限 600)。ホームから消して付け直すときは、このファイルを消してサービスを再起動する (コードも変わる)。
- 任意の設定 (`~/.config/homectl/homectl.json`): `"homekit": {"name": "homectl", "port": 51826, "poll": {"aircon": 60, "light": 60, "hue": 600}}`
- Pi の UDP 5353 (mDNS) と TCP 51826 が LAN から届くこと。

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

環境ごとの値 (ホスト名・ユーザー・鍵の場所・機器の IP・Hue 電球のアドレス・Tuya 照明の local_key) はコードに書かず、VPS の `/etc/homectl/homectl-vps.conf` と Pi の `~/.config/homectl/homectl.json` に置く。
