// homectl-printer: LAN のプリンタ (IPP Everywhere / AirPrint) で印刷し、状態とトナーの残りを見る。
// 印刷 (print) には MuPDF が要る (-tags mupdf でビルドする。README の「プリンタ」)。
//
//	homectl-printer status|jobs [--all]|job ID|cancel ID|discover
//	homectl-printer print [--type pdf|png|jpg|txt|html|...] [--pages 1-3,5] [--copies N]
//	                      [--sides one|long|short] [--color color|mono] [--title T] [--wait] [--dry-run] < 文書
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gw31415/homectl/internal/cli"
	"github.com/gw31415/homectl/internal/printer"
)

const usage = `usage: homectl-printer {status,print,jobs,job,cancel,discover} ...

  status               プリンタ (IPP) の状態・トナーの残り・用紙
  print [--type T] [--pages 1-3,5] [--copies N] [--sides one|long|short] [--color color|mono]
        [--title T] [--wait] [--dry-run] < 文書
                       標準入力の PDF・画像 (png/jpg/gif/bmp/tiff)・SVG・HTML・テキスト (UTF-8) を A4 で印刷する。
                       形式は中身から当てる (--type で指定も)。横長のページは回して縦の用紙に。
                       --wait は刷り終わるまで待つ。--dry-run は送らずにページ数だけ
  jobs [--all]         ジョブの一覧 (--all で終わったものも)
  job ID               ジョブ 1 つの状態
  cancel ID            ジョブを取り消す
  discover             LAN の IPP プリンタを探す (mDNS)
`

func main() { cli.Main(usage, run) }

func run(args []string) error {
	o, err := cli.Parse(args, "type", "pages", "copies", "sides", "color", "title", "wait!", "dry-run!", "all!")
	if err != nil {
		return err
	}
	act, err := o.Action("status", "print", "jobs", "job", "cancel", "discover")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	jobID := func() (int, error) {
		if len(o.Pos) != 2 {
			return 0, cli.UsageError("the following arguments are required: job id")
		}
		id, err := strconv.Atoi(o.Pos[1])
		if err != nil || id < 1 {
			return 0, cli.UsageError(fmt.Sprintf("job id: invalid: '%s'", o.Pos[1]))
		}
		return id, nil
	}
	switch act {
	case "discover":
		found, err := printer.Discover(3 * time.Second)
		if err != nil {
			return err
		}
		cli.PrintJSON(found, true)
		return nil
	case "status":
		st, err := printer.GetStatus(ctx)
		if err != nil {
			return err
		}
		cli.PrintJSON(st, false)
		return nil
	case "jobs":
		p, _, err := printer.Open(ctx)
		if err != nil {
			return err
		}
		jobs, err := p.Jobs(ctx, o.Flag("all"), 10)
		if err != nil {
			return err
		}
		cli.PrintJSON(jobs, false)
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
		cli.PrintJSON(j, false)
		return nil
	}
	// print
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		return cli.UsageError("印刷するもの (PDF・画像・テキストなど) を標準入力で渡す: homectl-printer print < file.pdf")
	}
	typ, err := o.Choice("type", printer.Formats...)
	if err != nil {
		return err
	}
	copies, err := o.IntIn("copies", 1, 20)
	if err != nil {
		return err
	}
	sides, err := o.Choice("sides", "one", "long", "short")
	if err != nil {
		return err
	}
	color, err := o.Choice("color", "color", "mono")
	if err != nil {
		return err
	}
	opt := printer.Options{
		Type: typ, Pages: o.Vals["pages"], Sides: map[string]string{"": "", "one": "one-sided",
			"long": "two-sided-long-edge", "short": "two-sided-short-edge"}[sides],
		Mono: color == "mono", Title: o.Vals["title"], DryRun: o.Flag("dry-run"),
	}
	if copies != nil {
		opt.Copies = *copies
	}
	res, err := printer.Print(ctx, os.Stdin, opt)
	if err != nil {
		return err
	}
	if !o.Flag("wait") || res.DryRun || res.JobID == 0 {
		cli.PrintJSON(res, false)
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
				cli.PrintJSON(res, false)
				if j.State != "completed" {
					return fmt.Errorf("ジョブ %d は %s (%s)", res.JobID, j.State, strings.Join(j.Reasons, ", "))
				}
				return nil
			}
		}
		if time.Now().After(deadline) {
			cli.PrintJSON(res, false)
			return fmt.Errorf("15 分待っても終わらない (ジョブ %d は %s)", res.JobID, res.State)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}
