# homectl

Raspberry Pi などから LAN 内の家電を標準プロトコルで操作する CLI。いまはエアコン (ECHONET Lite) と Philips Hue の Bluetooth 電球 (ブリッジなし、BLE で直接) に対応。ニトリ「ネクト」など Smart Life (Tuya) の Wi-Fi 照明にも対応。赤外線もクラウド API も使わない。

```mermaid
flowchart LR
    U[シェル / ほかのプログラム] --> P[homectl]
    I[iPhone<br/>ホームアプリ・Siri] -->|HomeKit<br/>LAN| P
    P -->|ECHONET Lite<br/>UDP 3610| A[エアコン]
    P -->|Bluetooth LE| H[Hue 電球]
    P -.->|Tuya ローカル<br/>TCP 6668| L["Wi-Fi 照明 (Tuya)"]
```

このリポジトリにあるのは CLI だけ。どのユーザーで動かすか、systemd の unit、外 (AI など) からの呼び方は、使う側で決める。作者の Raspberry Pi での使い方は [gw31415/dotfiles の pi/](https://github.com/gw31415/dotfiles/tree/main/pi) にある。

## しくみ

| 部分 | やること |
|---|---|
| `homectl` | Go で書いた 1 つのバイナリ (依存なし、約 10 MB)。エアコン (ECHONET Lite)、Tuya の照明、Hue 電球 (BlueZ の D-Bus 経由で BLE) を操作する |
| `homectl homekit` | HomeKit ブリッジとして常駐し、Apple の「ホーム」から家電を操作できるようにする ([brutella/hap](https://github.com/brutella/hap))。下の「Apple のホーム」 |
| `tools/homectl-tuya-keys` | Tuya の照明の local_key を一度だけ取り出す (Python) |
| `homectl presence` | iPhone などが家の LAN にいるかを確かめる (`check`)。位置情報と合わせて在宅を判定する API (`serve`)。下の「在宅の判定」 |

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

電球ごとに 1 行、`{"name", "address", "model", "power", "brightness", "ct"}` の JSON を出す。接続は毎回つないで切る。GATT の UUID と値の形は [HueBLE](https://github.com/flip-dots/HueBLE) に合わせてある。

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
  - `tools/homectl-tuya-keys` (PC などで。`pip install tuya-device-sharing-sdk cryptography` が要る): Home Assistant の Tuya 連携と同じ QR ログインを使う。Smart Life アプリの「ユーザーコード」を渡し、出てきた QR をアプリで読むと、照明の id と local_key をファイルに書く (表示はしない)。
    ```sh
    homectl-tuya-keys <ユーザーコード> --out light.json
    homectl light configure < light.json     # Pi で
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
- ホーム以外 (CLI・メーカーのアプリ) での変更は、定期的に読んで映す。既定はエアコンと照明 60 秒、Hue 600 秒 (Bluetooth をつなぐあいだスマホの Hue アプリが使えなくなるので長め)。
- ECHONET Lite のポートや Hue の接続は CLI と取り合わないようにしてある。

`homectl homekit` を systemd などで常駐させ (設定を持つユーザーで動かす)、ペアリングのコード (xxx-xx-xxx) をログから拾う。

ホームアプリの「+」→「アクセサリを追加」→「その他のオプション」で「homectl」を選び、上のコードを入れる。

- ペアリングの情報は `~/.local/share/homectl/homekit/` (権限 700)。ホームから消して付け直すときは、このディレクトリを消してサービスを再起動する (コードも変わる)。
- 以前の Python (HAP-python) 版から入れ替えたときは、初回起動時に `~/.local/share/homectl/homekit.state` を読んで同じ鍵・同じ番号 (aid / iid) で引き継ぐので、ペアリングし直さなくてよい。古いファイルは消さない。
- 任意の設定 (`~/.config/homectl/homectl.json`): `"homekit": {"name": "homectl", "port": 51826, "poll": {"aircon": 60, "light": 60, "hue": 600}}`
- Pi の UDP 5353 (mDNS) と TCP 51826 が LAN から届くこと。

## 在宅の判定 (位置情報 + Wi-Fi)

iPhone の位置情報と、家の Wi-Fi にいるかどうかを合わせて在宅を判定し、API で返す。家電をどう動かすかは決めない (よく変えるので、API を読むか状態が変わったときのコマンドで各自書く)。iPhone 側のオートメーションもホームハブも使わない。

```mermaid
flowchart LR
    I[iPhone<br/>OwnTracks] -->|位置 HTTP<br/>Tailscale| V["VPS<br/>homectl presence serve"]
    P["Pi<br/>homectl presence watch / check"] -->|Wi-Fi につないだ瞬間<br/>SSH の標準出力| V
    V -->|保険の確認<br/>SSH| P
    I -.->|DHCP| P
    V -->|GET /presence<br/>on_change| U[家電を動かすスクリプトなど]
```

| 状態 | 意味 |
|---|---|
| `away` | 家の半径の外 |
| `near` | 半径の中だが、家の Wi-Fi にはいない (帰る途中、家の前など) |
| `home` | 家の Wi-Fi にいる |

基本はイベントで動く。

- **帰宅**: iPhone は Wi-Fi につなぐたびに DHCP の要求をブロードキャストで送る (中に MAC がある)。Pi の `homectl presence watch` がこれを待ち受け、VPS がつないだままの SSH の標準出力で受けて、すぐ `home` にする。位置がまだ外でも `home`。
- **外出**: Wi-Fi から外れたときは何も流れないので、位置で拾う。[OwnTracks](https://owntracks.org/) (位置を送るだけのアプリ) の Region を出た通知 (`transition` の `leave`) が届いたら、すぐ `away`。半径の外の位置が届いたときも `away`。
- **保険の確認**: DHCP や Region の通知を取り逃したときのため、半径の中か `home` のあいだだけ、VPS が Pi に `homectl presence check` で確かめさせる (`near` は 300 秒おき、30 分続いたら 900 秒おき。`home` は 300 秒おき)。外にいるあいだ Pi には聞かない。
- `check` はその MAC アドレスの機器に UDP 5353 (mDNS) の問い合わせを送って Wi-Fi を起こし、mDNS の返事か ARP の応答で「いる」とする。IP は DHCP で変わるので見ない。近隣テーブルに無ければサブネット (/22 まで) の全員に 1 つずつ送って探す。
- ロック中の iPhone はたまに答えないので、`check` だけで `home` から `near` に戻すのは 10 分 (`away_after`) 見えなかったとき。
- 位置がまだ一度も届いていないあいだは、半径の中として扱う (Wi-Fi だけで判定する)。

### iPhone

- 設定 > Wi-Fi > 家のネットワークの (i) で「プライベート Wi-Fi アドレス」を **固定** にする (ローテーションだと MAC が変わって見失う)。その下の「Wi-Fi アドレス」が設定に書く `mac`。固定でも本体の MAC は出ず、このネットワーク専用のアドレスになる。
- OwnTracks: モードを HTTP、URL を `http://<VPS の tailnet 名>:8765/owntracks`、認証に `users` のユーザー名とパスワード。家の場所に半径つきの Region を `home` という名前で作る (設定の `region`)。出入りの通知はこの Region のものを使う。
- Tailscale の VPN を「オンデマンド接続」にしておく。つながっていないあいだの位置は OwnTracks が貯めておき、あとでまとめて送る (古い位置は捨てる)。

### API

どれも Basic 認証 (`users`)。

```sh
curl -u iphone:… http://<VPS>:8765/presence            # 今の状態
curl -u iphone:… -X POST http://<VPS>:8765/presence/check   # 今すぐ Pi に確かめさせる
```

```json
{"state": "home", "since": "…", "previous": "near",
 "location": {"lat": 35.68, "lon": 139.76, "accuracy_m": 30, "distance_m": 56, "inside": true, "at": "…"},
 "wifi": {"present": true, "ip": "192.168.0.5", "checked_at": "…", "last_seen": "…"}}
```

`on_change` のコマンドは状態が変わるたびに呼ばれ、標準入力に上の JSON、環境変数 `PRESENCE_STATE` と `PRESENCE_PREVIOUS` を受ける。例:

```sh
#!/bin/sh
case "$PRESENCE_PREVIOUS>$PRESENCE_STATE" in
  *">away") homectl ac off; homectl light off ;;
  "away>near") homectl ac on --mode cool --temp 26 ;;
esac
```

### 設定と起動

Pi で (`check` は root でなくてよい。`ip` コマンドを使う。`watch` は UDP 67 を開くので root か CAP_NET_BIND_SERVICE が要る。`sudo setcap cap_net_bind_service=+ep /usr/local/bin/homectl`):

```sh
homectl presence check --mac aa:bb:cc:dd:ee:ff     # {"mac":…,"present":true,"ip":…,"via":"mdns"}
homectl presence watch --mac aa:bb:cc:dd:ee:ff     # つなぐたびに {"mac":…,"present":true,"ip":…,"via":"dhcp"}。30 秒ごとに空行
```

`serve` は常に動いているホスト (VPS など) で。`check` と `watch` には Pi で上のコマンドを動かすコマンド (Pi への SSH など) を書く。末尾に `--mac <MAC>` を付けて呼ぶ。`watch` は切れたらつなぎ直す。

```sh
make vps       # dist/homectl-presence-linux-amd64 (arm64 なら make vps VPS_ARCH=arm64)
homectl presence serve --config /etc/homectl/presence.json
```

```json
{
  "listen": "100.64.0.1:8765",
  "home": {"lat": 35.6812, "lon": 139.7671, "radius_m": 300},
  "mac": "aa:bb:cc:dd:ee:ff",
  "users": {"iphone": "長いランダムな文字列"},
  "check": ["ssh", "agent@wakepi", "homectl", "presence", "check"],
  "watch": ["ssh", "-o", "ServerAliveInterval=30", "agent@wakepi", "homectl", "presence", "watch"],
  "region": "home",
  "on_change": ["/etc/homectl/on-presence-change"],
  "state_file": "/var/lib/homectl-presence/state.json",
  "interval": {"near": 300, "near_slow": 900, "home": 300},
  "away_after": 600
}
```

- `listen` は tailnet のアドレスにして、インターネットには出さない。
- `region`・`interval`・`away_after` は省略できる (値は上のとおり)。`check` を省くと `homectl presence check`、`watch` を省くと待ち受けない (保険の確認だけになる)。
- 設定ファイルには Basic 認証のパスワードが入るので、動かすユーザーだけが読めるようにする。

## 対応機器

- エアコン: ECHONET Lite の家庭用エアコン (クラス 0x0130) なら動くはず。確かめたのは Panasonic エオリア (無線 LAN 内蔵) だけ。
- 照明: Bluetooth 対応の Philips Hue。確かめたのは Hue white (LWA002) だけ。

## セットアップ


Pi とエアコンが同じ LAN にいること。UDP 3610 (マルチキャスト 224.0.23.0) が通ること。

ビルドは Go があればどこでも (Mac でも) できる。Pi Zero (ARMv6) 向け:

```sh
make pi        # = GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0 go build -o dist/homectl-linux-armv6 ./cmd/homectl
scp dist/homectl-linux-armv6 <Pi>:/tmp/homectl
```

Pi で:

```sh
sudo install -m755 /tmp/homectl /usr/local/bin/homectl
homectl discover      # エアコン (0130xx) が出れば OK
homectl ac status
```

64bit の OS なら `make arm64`。Python も venv も要らない。

Hue を使うなら、Bluetooth (BlueZ) を有効にする。

```sh
sudo rfkill unblock bluetooth && bluetoothctl power on
homectl hue discover
```

見つけたアドレスに名前を付けて `~/.config/homectl/homectl.json` に書く:

```json
{"hue": {"lights": {"desk": "XX:XX:XX:XX:XX:XX"}}}
```

## 設定

環境ごとの値 (機器の IP・Hue 電球のアドレス・Tuya 照明の local_key) はコードに書かず、`~/.config/homectl/homectl.json` に置く。
