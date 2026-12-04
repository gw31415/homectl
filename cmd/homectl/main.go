// homectl: LAN 内の家電を標準プロトコルで操作する。1 つのバイナリで全部入り。
//
//	homectl ac status
//	homectl ac on  [--mode auto|cool|heat|dry|fan] [--temp 16-30] [--fan auto|1-8]
//	homectl ac off
//	homectl ac set [--mode ...] [--temp ...] [--fan ...]     # 電源はそのまま
//	homectl discover                                          # ECHONET Lite 機器を探す
//	homectl light status|on|off|set [--brightness 1-100] [--color-temp 0-100]
//	homectl light discover | configure < light.json
//	homectl hue status|on|off|set [NAME] [--brightness 1-100] [--ct 153-500]
//	homectl hue discover
//	homectl homekit                                           # HomeKit ブリッジとして常駐
//	homectl presence watch --mac AA:BB:CC:DD:EE:FF [--interval 60] [--away-after 600]
//	                                                          # LAN につながった / 切れたを JSONL で流す
//	homectl printer status|jobs [--all]|job ID|cancel ID|discover
//	homectl printer print [--type pdf|png|jpg|txt|html|...] [--pages 1-3,5] [--copies N]
//	                      [--sides one|long|short] [--color color|mono] [--title T] [--wait] [--dry-run] < 文書
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gw31415/homectl/internal/config"
	"github.com/gw31415/homectl/internal/echonet"
	"github.com/gw31415/homectl/internal/homekit"
	"github.com/gw31415/homectl/internal/hue"
	"github.com/gw31415/homectl/internal/presence"
	"github.com/gw31415/homectl/internal/printer"
	"github.com/gw31415/homectl/internal/tuya"
)

var version = "dev"

const usage = `usage: homectl {ac,discover,light,hue,homekit,presence,printer,version} ...

  ac {status,on,off,set} [--mode auto|cool|heat|dry|fan] [--temp 16-30] [--fan auto|1-8]
                       エアコン (ECHONET Lite)
  discover             ECHONET Lite 機器を探す
  light {status,on,off,set,discover,configure} [--brightness 1-100] [--color-temp 0-100]
                       照明 (Tuya ローカル。ニトリ「ネクト」など)。色温度は 0 が電球色、100 が昼光色
  hue {status,on,off,set,discover} [NAME] [--brightness 1-100] [--ct 153-500]
                       Philips Hue (Bluetooth)。NAME を省くと設定にある電球すべて
  homekit              Apple の「ホーム」に出すブリッジとして常駐する
  presence watch --mac MAC [--interval 秒] [--away-after 秒]
                       その機器 (iPhone など) が LAN につながった / 切れたを、変わるたびに 1 行 JSON で出す。
                       つながったのは mDNS の告知を待ち受けて知る
  printer status       プリンタ (IPP) の状態・トナーの残り・用紙
  printer print [--type T] [--pages 1-3,5] [--copies N] [--sides one|long|short] [--color color|mono]
                [--title T] [--wait] [--dry-run] < 文書
                       標準入力の PDF・画像 (png/jpg/gif/bmp/tiff)・SVG・HTML・テキスト (UTF-8) を A4 で印刷する。
                       形式は中身から当てる (--type で指定も)。横長のページは回して縦の用紙に。
                       --wait は刷り終わるまで待つ。--dry-run は送らずにページ数だけ
  printer jobs [--all] ジョブの一覧 (--all で終わったものも)
  printer job ID       ジョブ 1 つの状態
  printer cancel ID    ジョブを取り消す
  printer discover     LAN の IPP プリンタを探す (mDNS)
`

// usageError は引数の間違い (終了コード 2)。
type usageError string

func (e usageError) Error() string { return string(e) }

func main() {
	if err := run(os.Args[1:]); err != nil {
		var ue usageError
		if errors.As(err, &ue) {
			fmt.Fprint(os.Stderr, usage)
			fmt.Fprintf(os.Stderr, "homectl: error: %s\n", ue)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "homectl: %v\n", err)
		os.Exit(1)
	}
}

// opts は argparse のように、位置引数とオプション (--key value / --key=value) を順不同で受ける。
type opts struct {
	pos  []string
	vals map[string]string
}

func parse(args []string, allowed ...string) (*opts, error) {
	o := &opts{vals: map[string]string{}}
	ok := map[string]bool{}
	flag := map[string]bool{} // 値を取らないもの ("dry-run!" のように ! を付けて渡す)
	for _, a := range allowed {
		if strings.HasSuffix(a, "!") {
			flag[strings.TrimSuffix(a, "!")] = true
			continue
		}
		ok[a] = true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-h" || a == "--help" {
			fmt.Print(usage)
			os.Exit(0)
		}
		if !strings.HasPrefix(a, "--") {
			o.pos = append(o.pos, a)
			continue
		}
		k, v, has := strings.Cut(a[2:], "=")
		if flag[k] && !has {
			o.vals[k] = "true"
			continue
		}
		if !ok[k] {
			return nil, usageError(fmt.Sprintf("unrecognized arguments: %s", a))
		}
		if !has {
			if i+1 >= len(args) {
				return nil, usageError(fmt.Sprintf("argument --%s: expected one argument", k))
			}
			i++
			v = args[i]
		}
		o.vals[k] = v
	}
	return o, nil
}

func (o *opts) intIn(name string, lo, hi int) (*int, error) {
	s, ok := o.vals[name]
	if !ok {
		return nil, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < lo || v > hi {
		return nil, usageError(fmt.Sprintf("argument --%s: invalid choice: '%s' (choose from %d-%d)", name, s, lo, hi))
	}
	return &v, nil
}

func (o *opts) choice(name string, choices ...string) (string, error) {
	s, ok := o.vals[name]
	if !ok {
		return "", nil
	}
	for _, c := range choices {
		if s == c {
			return s, nil
		}
	}
	return "", usageError(fmt.Sprintf("argument --%s: invalid choice: '%s' (choose from %s)", name, s, strings.Join(choices, ", ")))
}

func action(o *opts, what string, choices ...string) (string, error) {
	if len(o.pos) == 0 {
		return "", usageError(fmt.Sprintf("the following arguments are required: action (%s)", strings.Join(choices, ", ")))
	}
	for _, c := range choices {
		if o.pos[0] == c {
			return c, nil
		}
	}
	return "", usageError(fmt.Sprintf("argument action: invalid choice: '%s' (choose from %s)", o.pos[0], strings.Join(choices, ", ")))
}

func printJSON(v any, indent bool) {
	var b []byte
	if indent {
		b, _ = json.MarshalIndent(v, "", "  ")
	} else {
		b, _ = json.Marshal(v)
	}
	os.Stdout.Write(append(b, '\n'))
}

func run(args []string) error {
	if len(args) == 0 {
		return usageError("the following arguments are required: cmd")
	}
	switch args[0] {
	case "ac":
		return acCmd(args[1:])
	case "discover":
		el, err := echonet.Open()
		if err != nil {
			return err
		}
		defer el.Close()
		found, err := el.Discover(3 * time.Second)
		if err != nil {
			return err
		}
		printJSON(found, true)
		return nil
	case "light":
		return lightCmd(args[1:])
	case "hue":
		return hueCmd(args[1:])
	case "homekit":
		return homekit.Serve()
	case "presence":
		return presenceCmd(args[1:])
	case "printer":
		return printerCmd(args[1:])
	case "version", "--version":
		fmt.Println(version)
		return nil
	case "-h", "--help", "help":
		fmt.Print(usage)
		return nil
	}
	return usageError(fmt.Sprintf("argument cmd: invalid choice: '%s'", args[0]))
}

var fanChoices = []string{"auto", "1", "2", "3", "4", "5", "6", "7", "8"}

func acCmd(args []string) error {
	o, err := parse(args, "mode", "temp", "fan")
	if err != nil {
		return err
	}
	act, err := action(o, "ac", "status", "on", "off", "set")
	if err != nil {
		return err
	}
	mode, err := o.choice("mode", "auto", "cool", "heat", "dry", "fan")
	if err != nil {
		return err
	}
	temp, err := o.intIn("temp", 16, 30)
	if err != nil {
		return err
	}
	fan, err := o.choice("fan", fanChoices...)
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
	printJSON(st, false)
	return nil
}

func lightCmd(args []string) error {
	o, err := parse(args, "brightness", "color-temp")
	if err != nil {
		return err
	}
	act, err := action(o, "light", "status", "on", "off", "set", "discover", "configure")
	if err != nil {
		return err
	}
	bri, err := o.intIn("brightness", 1, 100)
	if err != nil {
		return err
	}
	ct, err := o.intIn("color-temp", 0, 100)
	if err != nil {
		return err
	}
	switch act {
	case "discover":
		found, err := tuya.Discover(15 * time.Second)
		if err != nil {
			return err
		}
		printJSON(found, true)
		return nil
	case "configure":
		r, err := tuya.Configure(os.Stdin)
		if err != nil {
			return err
		}
		printJSON(r, false)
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
	if err != nil {
		// 照明は最初の接続をときどき切る。少し待って 1 回だけやり直す
		time.Sleep(time.Second)
		if st, err = lc.Apply(power, bri, ct); err != nil {
			return err
		}
	}
	printJSON(st, false)
	return nil
}

func hueCmd(args []string) error {
	o, err := parse(args, "brightness", "ct")
	if err != nil {
		return err
	}
	act, err := action(o, "hue", "status", "on", "off", "set", "discover")
	if err != nil {
		return err
	}
	if len(o.pos) > 2 {
		return usageError(fmt.Sprintf("unrecognized arguments: %s", strings.Join(o.pos[2:], " ")))
	}
	bri, err := o.intIn("brightness", 1, 100)
	if err != nil {
		return err
	}
	ct, err := o.intIn("ct", 153, 500)
	if err != nil {
		return err
	}
	unlock, err := hue.Lock() // BLE の接続は 1 本ずつ
	if err != nil {
		return err
	}
	defer unlock()
	if act == "discover" {
		found, err := hue.Discover(10 * time.Second)
		if err != nil {
			return err
		}
		printJSON(found, true)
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
	if len(o.pos) == 2 {
		name := o.pos[1]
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
		printJSON(st, false)
	}
	return nil
}

func presenceCmd(args []string) error {
	o, err := parse(args, "mac", "interval", "away-after")
	if err != nil {
		return err
	}
	if _, err := action(o, "presence", "watch"); err != nil {
		return err
	}
	if o.vals["mac"] == "" {
		return usageError("the following arguments are required: --mac")
	}
	interval, err := o.intIn("interval", 5, 3600)
	if err != nil {
		return err
	}
	away, err := o.intIn("away-after", 10, 86400)
	if err != nil {
		return err
	}
	opt := presence.WatchOptions{MAC: o.vals["mac"], Interval: 60 * time.Second, AwayAfter: 600 * time.Second}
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

func printerCmd(args []string) error {
	o, err := parse(args, "type", "pages", "copies", "sides", "color", "title", "wait!", "dry-run!", "all!")
	if err != nil {
		return err
	}
	act, err := action(o, "printer", "status", "print", "jobs", "job", "cancel", "discover")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	jobID := func() (int, error) {
		if len(o.pos) != 2 {
			return 0, usageError("the following arguments are required: job id")
		}
		id, err := strconv.Atoi(o.pos[1])
		if err != nil || id < 1 {
			return 0, usageError(fmt.Sprintf("job id: invalid: '%s'", o.pos[1]))
		}
		return id, nil
	}
	switch act {
	case "discover":
		found, err := printer.Discover(3 * time.Second)
		if err != nil {
			return err
		}
		printJSON(found, true)
		return nil
	case "status":
		st, err := printer.GetStatus(ctx)
		if err != nil {
			return err
		}
		printJSON(st, false)
		return nil
	case "jobs":
		p, _, err := printer.Open(ctx)
		if err != nil {
			return err
		}
		jobs, err := p.Jobs(ctx, o.vals["all"] != "", 10)
		if err != nil {
			return err
		}
		printJSON(jobs, false)
		return nil
	case "job", "cancel":
		id, err := jobID()
		if err != nil {
			return err
		}
		p, _, err := printer.Open(ctx)
		if err != nil {
			return err
		}
		if act == "cancel" {
			if err := p.Cancel(ctx, id); err != nil {
				return err
			}
		}
		j, err := p.Job(ctx, id)
		if err != nil {
			return err
		}
		printJSON(j, false)
		return nil
	}
	// print
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		return usageError("印刷するもの (PDF・画像・テキストなど) を標準入力で渡す: homectl printer print < file.pdf")
	}
	typ, err := o.choice("type", printer.Formats...)
	if err != nil {
		return err
	}
	copies, err := o.intIn("copies", 1, 20)
	if err != nil {
		return err
	}
	sides, err := o.choice("sides", "one", "long", "short")
	if err != nil {
		return err
	}
	color, err := o.choice("color", "color", "mono")
	if err != nil {
		return err
	}
	opt := printer.Options{
		Type: typ, Pages: o.vals["pages"], Sides: map[string]string{"": "", "one": "one-sided",
			"long": "two-sided-long-edge", "short": "two-sided-short-edge"}[sides],
		Mono: color == "mono", Title: o.vals["title"], DryRun: o.vals["dry-run"] != "",
	}
	if copies != nil {
		opt.Copies = *copies
	}
	res, err := printer.Print(ctx, os.Stdin, opt)
	if err != nil {
		return err
	}
	if o.vals["wait"] == "" || res.DryRun || res.JobID == 0 {
		printJSON(res, false)
		return nil
	}
	p, _, err := printer.Open(ctx)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(15 * time.Minute)
	for {
		j, err := p.Job(ctx, res.JobID)
		if err == nil {
			res.State = j.State
			switch j.State {
			case "completed", "canceled", "aborted":
				printJSON(res, false)
				if j.State != "completed" {
					return fmt.Errorf("ジョブ %d は %s (%s)", res.JobID, j.State, strings.Join(j.Reasons, ", "))
				}
				return nil
			}
		}
		if time.Now().After(deadline) {
			printJSON(res, false)
			return fmt.Errorf("15 分待っても終わらない (ジョブ %d は %s)", res.JobID, res.State)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}
