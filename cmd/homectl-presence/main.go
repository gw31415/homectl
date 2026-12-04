// homectl-presence: iPhone などが LAN につながった / 切れたを、変わるたびに 1 行 JSON で出す。
//
//	homectl-presence watch --mac AA:BB:CC:DD:EE:FF [--interval 60] [--away-after 600]
package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gw31415/homectl/internal/cli"
	"github.com/gw31415/homectl/internal/presence"
)

const usage = `usage: homectl-presence watch --mac MAC [--interval 秒] [--away-after 秒]

その機器 (iPhone など) が LAN につながった / 切れたを、変わるたびに 1 行 JSON で出す。
つながったのは mDNS の告知を待ち受けて知る。
`

func main() { cli.Main(usage, run) }

func run(args []string) error {
	o, err := cli.Parse(args, "mac", "interval", "away-after")
	if err != nil {
		return err
	}
	if _, err := o.Action("watch"); err != nil {
		return err
	}
	if o.Vals["mac"] == "" {
		return cli.UsageError("the following arguments are required: --mac")
	}
	interval, err := o.IntIn("interval", 5, 3600)
	if err != nil {
		return err
	}
	away, err := o.IntIn("away-after", 10, 86400)
	if err != nil {
		return err
	}
	opt := presence.WatchOptions{MAC: o.Vals["mac"], Interval: 60 * time.Second, AwayAfter: 600 * time.Second}
	if interval != nil {
		opt.Interval = time.Duration(*interval) * time.Second
	}
	if away != nil {
		opt.AwayAfter = time.Duration(*away) * time.Second
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// SSH 越しに動かしたとき、つないだ側が切れたら止まるように、標準入力 (パイプかソケット) が閉じたら終わる。
	// /dev/null や端末のときは見ない。
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0 {
		ctx2, cancel := context.WithCancel(ctx)
		defer cancel()
		ctx = ctx2
		go func() {
			io.Copy(io.Discard, os.Stdin)
			cancel()
		}()
	}
	enc := json.NewEncoder(os.Stdout)
	return presence.Watch(ctx, opt, func(e presence.Event) error { return enc.Encode(e) })
}
