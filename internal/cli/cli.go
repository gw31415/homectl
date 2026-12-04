// Package cli は cmd/ 以下の各 CLI に共通の部分 (引数の読み方・JSON の出し方・終了コード)。
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Version は make が -X で埋める。
var Version = "dev"

// UsageError は引数の間違い (終了コード 2)。
type UsageError string

func (e UsageError) Error() string { return string(e) }

var name = filepath.Base(os.Args[0])
var usage string

// Main は各 CLI の main から呼ぶ。run の失敗を、引数の間違いなら使い方と終了コード 2、
// それ以外は終了コード 1 にする。version / --version と -h / --help / help はここで受ける。
func Main(u string, run func(args []string) error) {
	usage = u
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "version", "--version":
			fmt.Println(Version)
			return
		case "-h", "--help", "help":
			fmt.Print(usage)
			return
		}
	}
	if err := run(args); err != nil {
		var ue UsageError
		if errors.As(err, &ue) {
			fmt.Fprint(os.Stderr, usage)
			fmt.Fprintf(os.Stderr, "%s: error: %s\n", name, ue)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

// Opts は argparse のように、位置引数とオプション (--key value / --key=value) を順不同で受ける。
type Opts struct {
	Pos  []string
	Vals map[string]string
}

// Parse は args を読む。allowed は受け付けるオプションの名前。値を取らないものは "dry-run!" のように ! を付ける。
func Parse(args []string, allowed ...string) (*Opts, error) {
	o := &Opts{Vals: map[string]string{}}
	ok := map[string]bool{}
	flag := map[string]bool{}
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
			o.Pos = append(o.Pos, a)
			continue
		}
		k, v, has := strings.Cut(a[2:], "=")
		if flag[k] && !has {
			o.Vals[k] = "true"
			continue
		}
		if !ok[k] {
			return nil, UsageError(fmt.Sprintf("unrecognized arguments: %s", a))
		}
		if !has {
			if i+1 >= len(args) {
				return nil, UsageError(fmt.Sprintf("argument --%s: expected one argument", k))
			}
			i++
			v = args[i]
		}
		o.Vals[k] = v
	}
	return o, nil
}

// Flag は値を取らないオプションが付いていたか。
func (o *Opts) Flag(name string) bool { return o.Vals[name] != "" }

// IntIn は整数のオプション。付いていなければ nil。
func (o *Opts) IntIn(name string, lo, hi int) (*int, error) {
	s, ok := o.Vals[name]
	if !ok {
		return nil, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < lo || v > hi {
		return nil, UsageError(fmt.Sprintf("argument --%s: invalid choice: '%s' (choose from %d-%d)", name, s, lo, hi))
	}
	return &v, nil
}

// Choice は選択肢のオプション。付いていなければ ""。
func (o *Opts) Choice(name string, choices ...string) (string, error) {
	s, ok := o.Vals[name]
	if !ok {
		return "", nil
	}
	for _, c := range choices {
		if s == c {
			return s, nil
		}
	}
	return "", UsageError(fmt.Sprintf("argument --%s: invalid choice: '%s' (choose from %s)", name, s, strings.Join(choices, ", ")))
}

// Action は最初の位置引数 (status や on など)。
func (o *Opts) Action(choices ...string) (string, error) {
	if len(o.Pos) == 0 {
		return "", UsageError(fmt.Sprintf("the following arguments are required: action (%s)", strings.Join(choices, ", ")))
	}
	for _, c := range choices {
		if o.Pos[0] == c {
			return c, nil
		}
	}
	return "", UsageError(fmt.Sprintf("argument action: invalid choice: '%s' (choose from %s)", o.Pos[0], strings.Join(choices, ", ")))
}

// PrintJSON は v を JSON で 1 行 (indent なら整形して) 出す。
func PrintJSON(v any, indent bool) {
	var b []byte
	if indent {
		b, _ = json.MarshalIndent(v, "", "  ")
	} else {
		b, _ = json.Marshal(v)
	}
	os.Stdout.Write(append(b, '\n'))
}
