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
//
// homectl-ssh という名前で呼ぶと (シンボリックリンク)、authorized_keys の command= の入口として
// SSH_ORIGINAL_COMMAND の ac / hue / light / discover だけを通す。
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gw31415/homectl/internal/config"
	"github.com/gw31415/homectl/internal/echonet"
	"github.com/gw31415/homectl/internal/homekit"
	"github.com/gw31415/homectl/internal/hue"
	"github.com/gw31415/homectl/internal/tuya"
)

var version = "dev"

const usage = `usage: homectl {ac,discover,light,hue,homekit,version} ...

  ac {status,on,off,set} [--mode auto|cool|heat|dry|fan] [--temp 16-30] [--fan auto|1-8]
                       エアコン (ECHONET Lite)
  discover             ECHONET Lite 機器を探す
  light {status,on,off,set,discover,configure} [--brightness 1-100] [--color-temp 0-100]
                       照明 (Tuya ローカル。ニトリ「ネクト」など)。色温度は 0 が電球色、100 が昼光色
  hue {status,on,off,set,discover} [NAME] [--brightness 1-100] [--ct 153-500]
                       Philips Hue (Bluetooth)。NAME を省くと設定にある電球すべて
  homekit              Apple の「ホーム」に出すブリッジとして常駐する
`

// usageError は引数の間違い (終了コード 2)。
type usageError string

func (e usageError) Error() string { return string(e) }

func main() {
	var err error
	if filepath.Base(os.Args[0]) == "homectl-ssh" {
		err = sshEntry()
	} else {
		err = run(os.Args[1:])
	}
	if err != nil {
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

// sshEntry は authorized_keys の command= から呼ぶ。SSH_ORIGINAL_COMMAND は homectl の引数にだけ使い、シェルは通さない。
func sshEntry() error {
	args, err := shlexSplit(os.Getenv("SSH_ORIGINAL_COMMAND"))
	if err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "homectl" {
		args = args[1:]
	}
	if len(args) == 0 || !map[string]bool{"ac": true, "hue": true, "light": true, "discover": true}[args[0]] {
		fmt.Fprintln(os.Stderr, "homectl-ssh: 使えるのは homectl ac ... / hue ... / light ... / discover だけ")
		os.Exit(1)
	}
	return run(args)
}

// shlexSplit は Python の shlex.split (POSIX モード) と同じように分ける。
func shlexSplit(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			i++
			if i < len(s) {
				cur.WriteByte(s[i])
			}
			inWord = true
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, errors.New("引用符が閉じていない")
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
			inWord = true
		case c == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\\\"$`\n", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, errors.New("引用符が閉じていない")
			}
			inWord = true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		case c == '#' && !inWord:
			i = len(s)
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}

// opts は argparse のように、位置引数とオプション (--key value / --key=value) を順不同で受ける。
type opts struct {
	pos  []string
	vals map[string]string
}

func parse(args []string, allowed ...string) (*opts, error) {
	o := &opts{vals: map[string]string{}}
	ok := map[string]bool{}
	for _, a := range allowed {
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
