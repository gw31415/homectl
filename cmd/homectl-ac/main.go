// homectl-ac: エアコンを ECHONET Lite で操作する。
//
//	homectl-ac status
//	homectl-ac on  [--mode auto|cool|heat|dry|fan] [--temp 16-30] [--fan auto|1-8]
//	homectl-ac off
//	homectl-ac set [--mode ...] [--temp ...] [--fan ...]     # 電源はそのまま
//	homectl-ac discover                                       # LAN の ECHONET Lite 機器を探す
package main

import (
	"time"

	"github.com/gw31415/homectl/internal/cli"
	"github.com/gw31415/homectl/internal/echonet"
)

const usage = `usage: homectl-ac {status,on,off,set,discover} [--mode auto|cool|heat|dry|fan] [--temp 16-30] [--fan auto|1-8]

エアコン (ECHONET Lite)。どれも最後に状態を JSON で 1 行出す。
  status     状態 (室温 room_temp も)
  on / off   電源。on に --mode などを付けるとその設定でつける
  set        電源はそのままモード・温度・風量を変える
  discover   LAN 上の ECHONET Lite 機器を探す
`

func main() { cli.Main(usage, run) }

var fanChoices = []string{"auto", "1", "2", "3", "4", "5", "6", "7", "8"}

func run(args []string) error {
	o, err := cli.Parse(args, "mode", "temp", "fan")
	if err != nil {
		return err
	}
	act, err := o.Action("status", "on", "off", "set", "discover")
	if err != nil {
		return err
	}
	if act == "discover" {
		el, err := echonet.Open()
		if err != nil {
			return err
		}
		defer el.Close()
		found, err := el.Discover(3 * time.Second)
		if err != nil {
			return err
		}
		cli.PrintJSON(found, true)
		return nil
	}
	mode, err := o.Choice("mode", "auto", "cool", "heat", "dry", "fan")
	if err != nil {
		return err
	}
	temp, err := o.IntIn("temp", 16, 30)
	if err != nil {
		return err
	}
	fan, err := o.Choice("fan", fanChoices...)
	if err != nil {
		return err
	}
	st, err := echonet.WithAircon(func(el *echonet.EL, ip string) (*echonet.Status, error) {
		if act != "status" {
			var power *bool
			if act != "set" {
				p := act == "on"
				power = &p
			}
			if err := el.AirconSet(ip, echonet.Settings{Power: power, Mode: mode, Temp: temp, Fan: fan}); err != nil {
				return nil, err
			}
			time.Sleep(time.Second)
		}
		return el.AirconStatus(ip)
	})
	if err != nil {
		return err
	}
	cli.PrintJSON(st, false)
	return nil
}
