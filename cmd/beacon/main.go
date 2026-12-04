// beacon: Pi を iBeacon にする。iPhone (OwnTracks のビーコン領域など) が部屋に入った / 出たを判定できる。
//
//	beacon advertise   広告を出し続ける (systemd で常駐させる)
//	beacon show        iPhone に登録する UUID・major・minor を JSON で出す
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/gw31415/homectl/internal/beacon"
	"github.com/gw31415/homectl/internal/cli"
)

const usage = `usage: beacon {advertise|show}

Pi の Bluetooth から iBeacon の広告を出す (BlueZ の D-Bus 経由、root は要らない)。
  advertise  広告を出し続ける。止めるまで終わらない
  show       iPhone に登録する値 {"uuid","major","minor","power"} を出す

値は ~/.config/homectl/homectl.json の "beacon" ({"uuid","major","minor","power"})。
UUID が無ければ最初に作って書き込む。major・minor は 1 (0 は iOS で「どれでも」になるので使わない)。
`

func main() { cli.Main(usage, run) }

func run(args []string) error {
	o, err := cli.Parse(args)
	if err != nil {
		return err
	}
	act, err := o.Action("advertise", "show")
	if err != nil {
		return err
	}
	s, err := beacon.Load()
	if err != nil {
		return err
	}
	switch act {
	case "show":
		return json.NewEncoder(os.Stdout).Encode(s)
	default:
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return beacon.Advertise(ctx, s, func() {
			fmt.Fprintf(os.Stderr, "beacon: 広告中 uuid=%s major=%d minor=%d power=%d\n", s.UUID, s.Major, s.Minor, s.Power)
		})
	}
}
