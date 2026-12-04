# homectl

Raspberry Pi などから LAN 内の家電を標準プロトコルで操作する CLI 群。家電ごとに別の CLI (`aircon`・`lamp` など) になっていて、要るものだけを入れればよい。いまはエアコン (ECHONET Lite) と Philips Hue の Bluetooth 電球 (ブリッジなし、BLE で直接) に対応。ニトリ「ネクト」など Smart Life (Tuya) の Wi-Fi 照明と、LAN のプリンタ (IPP) にも対応。赤外線もクラウド API も使わない。

```mermaid
flowchart LR
    U[シェル / ほかのプログラム] --> AC[aircon] & HU[lamp] & LI[mainlight] & PR[printer]
    I[iPhone<br/>ホームアプリ・Siri] -->|HomeKit<br/>LAN| HK[homekit]
    HK --> A & H & L
    AC -->|ECHONET Lite<br/>UDP 3610| A[エアコン]
    HU -->|Bluetooth LE| H[Hue 電球]
    LI -.->|Tuya ローカル<br/>TCP 6668| L["Wi-Fi 照明 (Tuya)"]
    PR -->|IPP<br/>TCP 631| R[プリンタ]
```

このリポジトリにあるのは CLI だけ。どのユーザーで動かすか、systemd の unit、外 (AI など) からの呼び方は、使う側で決める。作者の Raspberry Pi での使い方は [gw31415/dotfiles の pi/](https://github.com/gw31415/dotfiles/tree/main/pi) にある。

## しくみ

| 部分 | やること |
|---|---|
| `aircon` | エアコン (ECHONET Lite)。下の「使い方」 |
| `lamp` | Hue 電球 (BlueZ の D-Bus 経由で BLE)。下の「Philips Hue」 |
| `mainlight` | Tuya の Wi-Fi 照明。下の「Smart Life (Tuya) の照明」 |
| `homekit` | HomeKit ブリッジとして常駐し、Apple の「ホーム」から家電を操作できるようにする ([brutella/hap](https://github.com/brutella/hap))。下の「Apple のホーム」 |
| `tools/homectl-tuya-keys` | Tuya の照明の local_key を一度だけ取り出す (Python) |
| `presence` | iPhone などが LAN につながった / 切れたを JSONL で流す。下の「Wi-Fi の接続を見張る」 |
| `beacon` | Pi を iBeacon にする。iPhone が部屋に入った / 出たを iPhone 側で判定する。下の「部屋の出入り (iBeacon)」 |
| `printer` | LAN のプリンタ (IPP Everywhere / AirPrint) で印刷し、状態とトナーの残りを見る。下の「プリンタ」 |

どれも Go で書いた依存なしの 1 バイナリ (`cmd/` の下に 1 つずつ。共通の部分は `internal/`)。MuPDF を静的リンクするのは印刷込みの `printer` だけ。設定はどれも同じ `~/.config/homectl/homectl.json` を読む。

エアコンの IP は最初に見つけたときに `~/.config/homectl/homectl.json` に覚え、応答がなくなったらマルチキャストで探し直す。

## 使い方 (Pi 上)

```sh
aircon status
aircon on --mode cool --temp 26     # --mode auto|cool|heat|dry|fan, --temp 16-30, --fan auto|1-8
aircon set --temp 25                 # 電源はそのまま
aircon off
aircon discover                      # LAN 上の ECHONET Lite 機器
```

どれも最後に状態を JSON で 1 行出す。

## Philips Hue (Bluetooth)

Bluetooth 対応の Hue 電球を、ブリッジも Zigbee ドングルも使わずに Pi 内蔵の Bluetooth で操作する。

```sh
lamp discover                          # 近くの Hue 電球 (10 秒)
lamp status                            # 設定にある電球すべて
lamp on desk --brightness 60           # 名前を付けると 1 つだけ。明るさ 1-100
lamp set desk --ct 370                 # 色温度 (mired, 153-500)。対応する電球だけ
lamp off
```

電球ごとに 1 行、`{"name", "address", "model", "power", "brightness", "ct"}` の JSON を出す。接続は毎回つないで切る。GATT の UUID と値の形は [HueBLE](https://github.com/flip-dots/HueBLE) に合わせてある。

- 最初の接続でペアリングする。電球がペアリングを受け付けるのは、工場出荷状態か、Hue アプリで「検出可能」にしたときだけ。リセットすると Bluetooth アドレスが変わる。
- ペアリングは BlueZ に残るので、2 回目からは何もしなくてよい。
- Pi が接続しているあいだは、スマホの Hue アプリからはつながらないことがある。
- 確かめたのは Hue white (LWA002) だけ。

## Smart Life (Tuya) の照明

Smart Life アプリ (Tuya) で操作できる Wi-Fi 照明を、LAN 内で直接操作する。ニトリ「スマート LED シーリングライト ネクト」(プロトコル 3.3) で確かめた。3.4 は偽の機器でしか試していない。

```sh
mainlight discover                              # Tuya 機器のブロードキャストを 15 秒聞く (id と版が分かる)
mainlight status
mainlight on --brightness 80 --color-temp 20    # 明るさ 1-100、色温度 0 (電球色) - 100 (昼光色)
mainlight off
```

- プロトコル 3.3 / 3.4 に対応。3.5 は未対応。暗号 (AES) も標準ライブラリだけで書いてある。
- 操作には機器の **device id** と **local_key** が要る。local_key は Tuya のクラウドにしかないので、一度だけ取り出す。アプリで機器を登録し直すと local_key は変わる。
  - `tools/homectl-tuya-keys` (PC などで。`pip install tuya-device-sharing-sdk cryptography` が要る): Home Assistant の Tuya 連携と同じ QR ログインを使う。Smart Life アプリの「ユーザーコード」を渡し、出てきた QR をアプリで読むと、照明の id と local_key をファイルに書く (表示はしない)。
    ```sh
    homectl-tuya-keys <ユーザーコード> --out light.json
    mainlight configure < light.json     # Pi で
    rm light.json
    ```
  - または [tinytuya](https://github.com/jasonacox/tinytuya) の `python -m tinytuya wizard` (Tuya IoT Platform の開発者アカウントが要る)。
- 設定 (`~/.config/homectl/homectl.json`、権限 600)。`mainlight configure` が書く。IP を省くと最初の操作のときに LAN で探して覚える:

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

DP (データポイント) は Tuya の照明 (カテゴリ `dj`) の標準 (20 電源 / 21 モード / 22 明るさ 10–1000 / 23 色温度 0–1000) を使う。機種で違うときは `"dps": {"power": "1", "mode": "2", "brightness": "3", "color_temp": "4"}` と `"range": {"brightness": [25, 255], "color_temp": [0, 255]}` で上書きする。`mainlight status` の `raw` に機器の生の DP が出るので、それを見て決める。

## Apple のホーム (HomeKit)

`homekit` を Pi で常駐させると、HomeKit ブリッジ「homectl」としてホームアプリに出る。iPhone と Pi が同じ LAN にいれば操作でき、ホームハブ (HomePod / Apple TV) があれば外出先やオートメーションからも使える。

| 家電 | ホームでの見え方 |
|---|---|
| エアコン | サーモスタット。オフ / 暖房 / 冷房 / 自動、設定温度 16–30 ℃、室温。除湿は「冷房」、送風は「自動」として見える |
| Tuya の照明 | 電球。オン・オフ、明るさ、色温度 (電球色 約 2700K – 昼光色 約 6500K) |
| Hue 電球 | 電球。オン・オフ、明るさ (設定の `hue.lights` ごと) |

- 設定にある家電だけを出す (エアコンは LAN で見つかったときだけ)。
- ホームからの操作はすぐ受け付けて、裏で順に送る。スライダーで続けて動かしたときは最後の値だけ送る。Hue は 1 回数秒かかる。
- ホーム以外 (CLI・メーカーのアプリ) での変更は、定期的に読んで映す。既定はエアコンと照明 60 秒、Hue 600 秒 (Bluetooth をつなぐあいだスマホの Hue アプリが使えなくなるので長め)。
- ECHONET Lite のポートや Hue の接続は CLI と取り合わないようにしてある。

`homekit` を systemd などで常駐させ (設定を持つユーザーで動かす)、ペアリングのコード (xxx-xx-xxx) をログから拾う。

ホームアプリの「+」→「アクセサリを追加」→「その他のオプション」で「homectl」を選び、上のコードを入れる。

- ペアリングの情報は `~/.local/share/homectl/homekit/` (権限 700)。ホームから消して付け直すときは、このディレクトリを消してサービスを再起動する (コードも変わる)。
- 以前の Python (HAP-python) 版から入れ替えたときは、初回起動時に `~/.local/share/homectl/homekit.state` を読んで同じ鍵・同じ番号 (aid / iid) で引き継ぐので、ペアリングし直さなくてよい。古いファイルは消さない。
- 任意の設定 (`~/.config/homectl/homectl.json`): `"homekit": {"name": "homectl", "port": 51826, "poll": {"aircon": 60, "light": 60, "hue": 600}}`
- Pi の UDP 5353 (mDNS) と TCP 51826 が LAN から届くこと。

## Wi-Fi の接続を見張る (presence)

iPhone などが家の LAN につながった / 切れたを見張り、変わるたびに 1 行の JSON (JSONL) を標準出力に流す。常駐のサービスにはせず、動かしているあいだだけ流す。位置情報や在宅の判定、家電をどう動かすかは、これを読む側で決める。

```sh
presence watch --mac aa:bb:cc:dd:ee:ff [--interval 60] [--away-after 600]
```

```json
{"mac":"aa:bb:cc:dd:ee:ff","state":"disconnected","via":"start","at":"2026-12-04T15:20:00+09:00"}
{"mac":"aa:bb:cc:dd:ee:ff","state":"connected","ip":"192.168.0.5","via":"announce","at":"2026-12-04T18:31:12+09:00"}
{"mac":"aa:bb:cc:dd:ee:ff","state":"disconnected","ip":"192.168.0.5","via":"check","at":"2026-12-05T08:52:40+09:00"}
```

- 始めたときに今の状態を 1 行、その後は変わったときだけ出す。
- **つながった**: iPhone は Wi-Fi につなぐと、すぐ mDNS (Bonjour) の告知を 224.0.0.251:5353 に何度も送る。それを待ち受け、送り元の IP の MAC を近隣テーブルで引いて一致すれば、つないだ瞬間に出す (`via: announce`)。DHCP は前のアドレスを使い回すときに送られない (実機で確かめた) ので使わない。特別な権限は要らない (avahi などとポートを分け合う)。
- **切れた**: Wi-Fi から外れたときは何も流れないので、つながっているあいだだけ `--interval` 秒ごとに確かめ (そのあいだに届いた mDNS も見えたに数える)、`--away-after` 秒見えなければ切れたとする (`via: check`)。ロック中の iPhone はたまに答えないので余裕を持たせる。切れているあいだは何も送らない。
- 確かめかた: その MAC アドレスの機器に UDP 5353 (mDNS) の問い合わせを送って Wi-Fi を起こし、mDNS の返事か ARP の応答 (`ip neigh`) を見る。IP は DHCP で変わるので見ない。近隣テーブルに無ければサブネット (/22 まで) の全員に 1 つずつ送って探す。
- 標準入力がパイプかソケットなら、閉じたときに終わる (SSH 越しに動かしたとき、つないだ側が切れたら止まる)。

iPhone では、設定 > Wi-Fi > 家のネットワークの (i) で「プライベート Wi-Fi アドレス」を **固定** にする (ローテーションだと MAC が変わって見失う)。その下の「Wi-Fi アドレス」を `--mac` に渡す。固定でも本体の MAC は出ず、このネットワーク専用のアドレスになる。

## 部屋の出入り (iBeacon)

Pi 内蔵の Bluetooth から iBeacon の広告を出す。機器は増やさない。入った / 出たを判定するのは iPhone (iOS のビーコン領域の監視) で、OwnTracks などに UUID・major・minor を登録して使う。

```sh
beacon advertise    # 広告を出し続ける (systemd で常駐させる)
beacon show         # {"uuid","major","minor","power"}。iPhone に登録する値
```

- BlueZ の D-Bus (`LEAdvertisingManager1`) に登録するだけなので root は要らない。広告は peripheral + Discoverable (broadcast では BlueZ が Flags を付けず、iOS が iBeacon と認めない)。GATT のサービスは出さない。Hue 電球への接続と並べて出せる。
- 値は設定の `"beacon"`。UUID は最初に作って書き込む (iPhone に登録したら変えない)。major・minor は 1 から (0 は iOS で「どれでも」の意味になる)。
- bluetoothd が止まる・広告を外されると終了コード 1 で終わる。systemd の `Restart=always` で起動し直す前提。
- iOS の判定は入るのに数秒〜十数秒、出るのに 30 秒ほどかかる。電波は壁を通るので、境目は部屋の壁ちょうどにはならない。

## プリンタ (IPP)

AirPrint / IPP Everywhere に対応したプリンタを、CUPS を使わずに IPP で直接使う。常駐はしない。

```sh
printer status                       # 状態・トナー (%)・用紙
printer print < doc.pdf              # 印刷 (A4)。形式は中身から当てる
printer print --sides long --color mono --pages 1-3 --copies 2 --title 見積書 < doc.pdf
echo 'こんにちは' | printer print     # テキスト (UTF-8)
printer print --wait < doc.pdf       # 刷り終わるまで待つ (失敗なら終了コード 1)
printer print --dry-run < doc.pdf    # 送らずにページ数だけ
printer jobs [--all]                 # ジョブの一覧
printer job 12 / cancel 12
printer discover                     # LAN の IPP プリンタ (mDNS)
```

- 文書は標準入力で渡す (SSH 越しでも `ssh pi printer print < doc.pdf` でよい)。32 MB まで。
- 受け付けるのは PDF・PNG・JPEG・GIF・BMP・TIFF・SVG・HTML・テキスト (UTF-8)・EPUB など、[MuPDF](https://mupdf.com/) の開けるもの。
- PDF を受け付けないプリンタが多いので、MuPDF で 1 ページずつ A4 600dpi に描き、PWG ラスタにして送る。帯 (64 行) ごとに描くのでメモリは 20 MB ほどで済み、Pi Zero でも 1 ページ 4 秒ほど。macOS の AirPrint も PDF を 600dpi のラスタ (image/urf) にして送っており、アンチエイリアスを切って描くことで、Mac から刷ったものとほぼ画素の単位で揃えてある。
- MuPDF (C、AGPL-3.0) は cgo で静的リンクする。**このリポジトリには含めない**ので、印刷を使うなら MuPDF を用意してビルドする。用意しないでビルドした printer (`make pi`) では `print` だけが使えない (状態・ジョブは使える)。

  ```sh
  # MuPDF のソースを取ってきて、zig で ARMv6 (Pi Zero) 向けにビルドする (Mac で 1〜2 分)
  curl -LO https://mupdf.com/downloads/archive/mupdf-1.26.10-source.tar.gz && tar xzf mupdf-1.26.10-source.tar.gz
  make -C mupdf-1.26.10-source -j8 libs OS=Linux build=release HAVE_X11=no HAVE_GLUT=no HAVE_CURL=no \
    CC="zig cc -target arm-linux-musleabihf -mcpu=arm1176jzf_s" CXX="zig c++ -target arm-linux-musleabihf -mcpu=arm1176jzf_s" AR="zig ar" \
    XCFLAGS="-DTOFU_CJK_EXT -DTOFU_EMOJI -DTOFU_HISTORIC -DTOFU_SYMBOL -DTOFU_SIL -DFZ_ENABLE_JS=0"
  make pi-mupdf MUPDF=$PWD/mupdf-1.26.10-source   # → dist/linux-armv6/printer (約 30 MB、静的リンク)
  ```

  リンクしたバイナリを人に配るなら、MuPDF の AGPL に従うこと。作者は dotfiles の pi/ でこれを自動でやっている。
- 画像と SVG は用紙いっぱいに広げ、PDF は原寸 (A4 より大きければ縮める)。横長のページは 90 度回す。テキストと HTML は A4 に流し込む (日本語のフォントは MuPDF に入っている)。`HOMECTL_PRINT_TO=<ファイル>` を付けると、送らずに PWG ラスタをファイルに書く。
- 両面 (`--sides long|short`) の裏面の向きは、プリンタの `pwg-raster-document-sheet-back` が `rotated` のもの (Brother など) に合わせてある。
- プリンタの場所は最初に mDNS で見つけて設定の `printer` に覚える。応答がなくなったら探し直し、UUID が同じものを選ぶ。
- 確かめたのは Brother HL-L3230CDW だけ。

## 対応機器

- エアコン: ECHONET Lite の家庭用エアコン (クラス 0x0130) なら動くはず。確かめたのは Panasonic エオリア (無線 LAN 内蔵) だけ。
- 照明: Bluetooth 対応の Philips Hue。確かめたのは Hue white (LWA002) だけ。
- プリンタ: PWG ラスタ (IPP Everywhere) を受け付けるもの。確かめたのは Brother HL-L3230CDW だけ。

## セットアップ


Pi とエアコンが同じ LAN にいること。UDP 3610 (マルチキャスト 224.0.23.0) が通ること。

ビルドは Go があればどこでも (Mac でも) できる。Pi Zero (ARMv6) 向け:

```sh
make pi        # → dist/linux-armv6/aircon など (cmd/ の下を 1 つずつ GOARM=6 CGO_ENABLED=0 でビルド)
scp dist/linux-armv6/aircon <Pi>:/tmp/     # 要るものだけ
```

Pi で:

```sh
sudo install -m755 /tmp/aircon /usr/local/bin/
aircon discover   # エアコン (0130xx) が出れば OK
aircon status
```

64bit の OS なら `make arm64`。Python も venv も要らない。

Hue を使うなら、Bluetooth (BlueZ) を有効にする。

```sh
sudo rfkill unblock bluetooth && bluetoothctl power on
lamp discover
```

見つけたアドレスに名前を付けて `~/.config/homectl/homectl.json` に書く:

```json
{"hue": {"lights": {"desk": "XX:XX:XX:XX:XX:XX"}}}
```

## 設定

環境ごとの値 (機器の IP・Hue 電球のアドレス・Tuya 照明の local_key) はコードに書かず、`~/.config/homectl/homectl.json` に置く。
