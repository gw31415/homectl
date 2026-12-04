// homectl-hue: Philips Hue の Bluetooth 電球を、ブリッジなしで BLE で直接操作する。
//
//	homectl-hue status|on|off|set [NAME] [--brightness 1-100] [--ct 153-500]
//	homectl-hue discover
package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/gw31415/homectl/internal/cli"
	"github.com/gw31415/homectl/internal/config"
	"github.com/gw31415/homectl/internal/hue"
)

const usage = `usage: homectl-hue {status,on,off,set,discover} [NAME] [--brightness 1-100] [--ct 153-500]

Philips Hue (Bluetooth)。NAME を省くと設定にある電球すべて。電球ごとに JSON を 1 行出す。
  status / on / off / set   set は電源はそのまま。--ct は色温度 (mired)
  discover                  近くの Hue 電球を探す (10 秒)
`

func main() { cli.Main(usage, run) }

func run(args []string) error {
	o, err := cli.Parse(args, "brightness", "ct")
	if err != nil {
		return err
	}
	act, err := o.Action("status", "on", "off", "set", "discover")
	if err != nil {
		return err
	}
	if len(o.Pos) > 2 {
		return cli.UsageError(fmt.Sprintf("unrecognized arguments: %s", strings.Join(o.Pos[2:], " ")))
	}
	bri, err := o.IntIn("brightness", 1, 100)
	if err != nil {
		return err
	}
	ct, err := o.IntIn("ct", 153, 500)
	if err != nil {
		return err
	}
	unlock, err := hue.Lock() // BLE の接続は 1 本ずつ (HomeKit の常駐とも)
	if err != nil {
		return err
	}
	defer unlock()
	if act == "discover" {
		found, err := hue.Discover(10 * time.Second)
		if err != nil {
			return err
		}
		cli.PrintJSON(found, true)
		return nil
	}
	conf, err := config.Load()
	if err != nil {
		return err
	}
	lights := conf.HueLights()
	if len(lights) == 0 {
		return fmt.Errorf("Hue 電球が設定されていない (%s の hue.lights)", config.Path())
	}
	if len(o.Pos) == 2 {
		name := o.Pos[1]
		var sel []config.HueLight
		var names []string
		for _, l := range lights {
			names = append(names, l.Name)
			if l.Name == name {
				sel = append(sel, l)
			}
		}
		if len(sel) == 0 {
			return fmt.Errorf("Hue 電球 %s は設定にない (あるのは %s)", name, strings.Join(names, ", "))
		}
		lights = sel
	}
	for _, l := range lights {
		st, err := hue.Control(l.Name, l.Address, act, bri, ct)
		if err != nil {
			return err
		}
		cli.PrintJSON(st, false)
	}
	return nil
}
