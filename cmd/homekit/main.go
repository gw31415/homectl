// homekit: エアコン・照明・Hue (と wakepi の Mac の画面) を Apple の「ホーム」(HomeKit) に出すブリッジとして常駐する。
// systemd の homectl-homekit@.service から動かす。
package main

import (
	"fmt"
	"strings"

	"github.com/gw31415/homectl/internal/cli"
	"github.com/gw31415/homectl/internal/homekit"
)

const usage = `usage: homekit

エアコン・照明・Hue を Apple の「ホーム」に出す HomeKit ブリッジとして常駐する。
ペアリングのコードはログ (標準エラー) に出る。
`

func main() {
	cli.Main(usage, func(args []string) error {
		if len(args) > 0 {
			return cli.UsageError(fmt.Sprintf("unrecognized arguments: %s", strings.Join(args, " ")))
		}
		return homekit.Serve()
	})
}
