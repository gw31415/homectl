// mainlight: Smart Life (Tuya) の Wi-Fi 照明 (ニトリ「ネクト」など) を LAN 内で操作する。
//
//	mainlight status|on|off|set [--brightness 1-100] [--color-temp 0-100]
//	mainlight discover
//	mainlight configure < light.json
package main

import (
	"errors"
	"os"
	"time"

	"github.com/gw31415/homectl/internal/cli"
	"github.com/gw31415/homectl/internal/tuya"
)

const usage = `usage: mainlight {status,on,off,set,discover,configure} [--brightness 1-100] [--color-temp 0-100]

照明 (Tuya ローカル。ニトリ「ネクト」など)。色温度は 0 が電球色、100 が昼光色。
  status / on / off / set   状態を JSON で 1 行出す。set は電源はそのまま
  discover                  Tuya 機器のブロードキャストを 15 秒聞く
  configure < light.json    id と local_key を設定に入れる
`

func main() { cli.Main(usage, run) }

func run(args []string) error {
	o, err := cli.Parse(args, "brightness", "color-temp")
	if err != nil {
		return err
	}
	act, err := o.Action("status", "on", "off", "set", "discover", "configure")
	if err != nil {
		return err
	}
	bri, err := o.IntIn("brightness", 1, 100)
	if err != nil {
		return err
	}
	ct, err := o.IntIn("color-temp", 0, 100)
	if err != nil {
		return err
	}
	switch act {
	case "discover":
		found, err := tuya.Discover(15 * time.Second)
		if err != nil {
			return err
		}
		cli.PrintJSON(found, true)
		return nil
	case "configure":
		r, err := tuya.Configure(os.Stdin)
		if err != nil {
			return err
		}
		cli.PrintJSON(r, false)
		return nil
	}
	var power *bool
	if act == "on" || act == "off" {
		p := act == "on"
		power = &p
	}
	lc, err := tuya.Load()
	if err != nil {
		return err
	}
	st, err := lc.Apply(power, bri, ct)
	if err != nil && !errors.Is(err, tuya.ErrNotFound) {
		// 照明は最初の接続をときどき切る。少し待って 1 回だけやり直す (LAN で見つからなかったときは探し直さない)
		time.Sleep(time.Second)
		if st, err = lc.Apply(power, bri, ct); err != nil {
			return err
		}
	}
	cli.PrintJSON(st, false)
	return nil
}
