# iBeacon で部屋の出入りを検知する試み (2026-12-04、中止)

Raspberry Pi Zero W (wakepi) の内蔵 Bluetooth から iBeacon を出し、iPhone の OwnTracks のビーコン領域で
部屋に入った / 出たを判定して VPS の在宅判定 (dotfiles の home-presence) に流そうとした。機器は増やさない前提。
iPhone が一度も反応しなかったので中止し、コードは消した (下のコミットに残っている)。

## 作ったもの

- homectl `beacon advertise|show` (3538ed6, 85937a2)。BlueZ の D-Bus `LEAdvertisingManager1.RegisterAdvertisement`
  に Apple の製造者データ (`02 15` + UUID + major + minor + measured power) を登録する。root 不要。
  UUID は `~/.config/homectl/homectl.json` の `"beacon"` に初回だけ作って書く。
- dotfiles (dd7a5d8): `homectl-beacon@agent.service`、agent の許可リストに `beacon show`、
  home-presence が OwnTracks の transition (`t: "b"`) を `room` として流す。
- OwnTracks (iOS) の Regions に名前 `room`、半径 0、UUID・major 1・minor 1 を登録 (緯度経度は空欄)。

## 試したことと結果

| # | Pi の広告 | 確認したこと (Pi 側) | iPhone / VPS |
|---|---|---|---|
| 1 | Type `broadcast` (ADV_NONCONN_IND)、間隔は既定 | `btmgmt advinfo` で 1 件登録。`lamp status` 後も広告が残る (Hue と共存 OK) | 近くにいても transition 0 件 |
| 2 | Type `peripheral` + `Discoverable` (Flags 0x06 付き、ADV_IND)、間隔 100-200 ms | btmon で Flags 0x06 と Apple iBeacon のデータ (major 1・minor 1・-59 dBm) を確認。`lamp` の接続中は広告が止まり、終わると戻る | 近くで約 35 分待っても 0 件 |
| 3 | 2 のまま、広告を 21:28:36〜21:30:21 JST (約 1 分 45 秒) 止めて戻す (iOS に出た→入ったを起こさせる) | 停止中は `advinfo` 0 件、再開後 1 件 | 0 件。OwnTracks からは位置の更新も含め何も届かず |

- 1 の原因として、BlueZ は `broadcast` の広告に Flags (AD 0x01) を付けない (linux-bluetooth ML でメンテナが明言)。
  iOS がこれを iBeacon と認めない報告があるので 2 に変えた。
- 2・3 でも反応がなかった理由は特定できていない。確かめていないこと:
  - iPhone 側で通知が出ていたか、OwnTracks の領域の設定 (半径 0 になっていたか、UUID の打ち間違い)、Bluetooth のオン。
  - 別のアプリ (UUID を指定して ranging するもの) で iPhone から見えるか。
  - 登録時にすでに領域の中にいた場合、iOS が enter を出さない可能性 (3 で切り分けようとしたが結果は 0 件)。
- 共存について: Pi Zero W の BCM43430 で、iBeacon の広告と Hue (BLE central) の接続は同時に動いた。
  ADV_IND にすると接続中だけ広告が止まる。

## もう一度やるなら

1. iPhone で ranging できるアプリで Pi の UUID が見えるかを先に確かめる (OwnTracks と切り分ける)。
2. 見えなければ Pi の広告 (Flags・ADV_NONCONN_IND + Flags 0x04 を `Data` で入れるなど) を疑う。
3. 見えれば OwnTracks の領域の設定と、外から入る動きで試す。
