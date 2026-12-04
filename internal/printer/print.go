package printer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxInput は受け取る文書の大きさの上限。
const MaxInput = 32 << 20

// tmpBase は一時ファイルの置き場。途中で殺されて残った古いものはここで片付ける。
func tmpBase() string {
	base := os.TempDir()
	if fi, err := os.Stat("/var/tmp"); err == nil && fi.IsDir() {
		base = "/var/tmp"
	}
	if old, _ := filepath.Glob(filepath.Join(base, "homectl-print-*")); len(old) > 0 {
		for _, d := range old {
			if fi, err := os.Stat(d); err == nil && time.Since(fi.ModTime()) > time.Hour {
				os.RemoveAll(d)
			}
		}
	}
	return base
}

// Formats は --type に渡せる形式。mutool が開けるもの。
var Formats = []string{"pdf", "png", "jpg", "gif", "bmp", "tiff", "svg", "html", "txt", "epub", "xps", "cbz"}

// Options は印刷の指定。
type Options struct {
	Type   string // 空なら中身から判断
	Pages  string // "1-3,5"。空なら全部
	Copies int
	Sides  string // one-sided / two-sided-long-edge / two-sided-short-edge
	Mono   bool
	Title  string
	DryRun bool // 送らずに、何ページになるかだけ返す
}

// Result は送ったジョブ。
type Result struct {
	JobID  int    `json:"job_id,omitempty"`
	State  string `json:"state,omitempty"`
	Pages  int    `json:"pages"`
	Type   string `json:"type"`
	Sheets int    `json:"sheets"`
	DryRun bool   `json:"dry_run,omitempty"`
}

// Sniff は先頭のバイトから形式を当てる。
func Sniff(b []byte) string {
	head := b[:min(len(b), 512)]
	lower := bytes.ToLower(bytes.TrimLeft(head, " \t\r\n\xef\xbb\xbf"))
	switch {
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return "pdf"
	case bytes.HasPrefix(head, []byte("\x89PNG")):
		return "png"
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		return "jpg"
	case bytes.HasPrefix(head, []byte("GIF8")):
		return "gif"
	case bytes.HasPrefix(head, []byte("BM")):
		return "bmp"
	case bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		return "tiff"
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		if bytes.Contains(head, []byte("application/epub+zip")) {
			return "epub"
		}
		return "cbz"
	case bytes.HasPrefix(lower, []byte("<svg")),
		bytes.HasPrefix(lower, []byte("<?xml")) && bytes.Contains(lower, []byte("<svg")):
		return "svg"
	case bytes.HasPrefix(lower, []byte("<!doctype html")), bytes.HasPrefix(lower, []byte("<html")),
		bytes.HasPrefix(lower, []byte("<?xml")) && bytes.Contains(lower, []byte("<html")):
		return "html"
	}
	s := b[:min(len(b), 64<<10)]
	if bytes.IndexByte(s, 0) >= 0 {
		return ""
	}
	// 64 KB で切ったところが文字の途中かもしれないので、末尾を 3 バイトまで削って確かめる
	for k := 0; k < 4 && len(s) > 0; k++ {
		if utf8.Valid(s) {
			return "txt"
		}
		if len(s) == len(b) {
			break
		}
		s = s[:len(s)-1]
	}
	return ""
}

type pageBox struct {
	num  int
	w, h float64 // 向き (Rotate) を入れたあとの大きさ (pt)
}

var (
	rePage = regexp.MustCompile(`<page pagenum="(\d+)"`)
	reBox  = regexp.MustCompile(`<(MediaBox|CropBox) l="([-\d.]+)" b="([-\d.]+)" r="([-\d.]+)" t="([-\d.]+)"`)
	reRot  = regexp.MustCompile(`<Rotate v="(-?\d+)"`)
)

// pdfPages は mutool pages で各ページの大きさを読む。
func pdfPages(ctx context.Context, path string) ([]pageBox, error) {
	out, err := exec.CommandContext(ctx, "mutool", "pages", path).Output()
	if err != nil {
		return nil, mutoolErr("mutool pages", err)
	}
	var pages []pageBox
	var cur *pageBox
	var crop bool
	var rot int
	done := func() {
		if cur != nil {
			if rot%180 != 0 {
				cur.w, cur.h = cur.h, cur.w
			}
			pages = append(pages, *cur)
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		if m := rePage.FindStringSubmatch(line); m != nil {
			done()
			n, _ := strconv.Atoi(m[1])
			cur, crop, rot = &pageBox{num: n}, false, 0
			continue
		}
		if cur == nil {
			continue
		}
		if m := reBox.FindStringSubmatch(line); m != nil && !(crop && m[1] == "MediaBox") {
			f := func(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
			cur.w, cur.h = f(m[4])-f(m[2]), f(m[5])-f(m[3])
			if cur.w < 0 {
				cur.w = -cur.w
			}
			if cur.h < 0 {
				cur.h = -cur.h
			}
			crop = crop || m[1] == "CropBox"
		}
		if m := reRot.FindStringSubmatch(line); m != nil {
			rot, _ = strconv.Atoi(m[1])
		}
	}
	done()
	if len(pages) == 0 {
		return nil, errors.New("ページが 1 つもない")
	}
	return pages, nil
}

func mutoolErr(what string, err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		msg := strings.TrimSpace(string(ee.Stderr))
		var keep []string
		for _, l := range strings.Split(msg, "\n") {
			if !strings.HasPrefix(l, "warning:") {
				keep = append(keep, l)
			}
		}
		if len(keep) > 0 {
			msg = strings.Join(keep, "; ")
		}
		return fmt.Errorf("%s: %s", what, msg)
	}
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("mutool が無い (apt install mupdf-tools)")
	}
	return fmt.Errorf("%s: %w", what, err)
}

// selectPages は "1-3,5,N" を解く (N は最後のページ)。
func selectPages(spec string, all []pageBox) ([]pageBox, error) {
	if strings.TrimSpace(spec) == "" {
		return all, nil
	}
	last := len(all)
	num := func(s string) (int, error) {
		s = strings.TrimSpace(s)
		if s == "N" || s == "n" {
			return last, nil
		}
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 || v > last {
			return 0, fmt.Errorf("ページ %q は 1-%d の外", s, last)
		}
		return v, nil
	}
	var out []pageBox
	for _, part := range strings.Split(spec, ",") {
		a, b, isRange := strings.Cut(part, "-")
		lo, err := num(a)
		if err != nil {
			return nil, err
		}
		hi := lo
		if isRange {
			if hi, err = num(b); err != nil {
				return nil, err
			}
		}
		step := 1
		if hi < lo {
			step = -1
		}
		for i := lo; ; i += step {
			out = append(out, all[i-1])
			if i == hi {
				break
			}
		}
	}
	return out, nil
}

// Print は文書 (r) を A4 にして送る。
func Print(ctx context.Context, r io.Reader, opt Options) (Result, error) {
	// 受け取ったものは一時ファイルに流す (Pi の /tmp はメモリ上なので、あれば /var/tmp に)。
	dir, err := os.MkdirTemp(tmpBase(), "homectl-print-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in")
	f, err := os.OpenFile(in, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return Result{}, err
	}
	n, err := io.Copy(f, io.LimitReader(r, MaxInput+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Result{}, err
	}
	if n == 0 {
		return Result{}, errors.New("標準入力が空。印刷するもの (PDF・画像・テキストなど) を標準入力で渡す")
	}
	if n > MaxInput {
		return Result{}, fmt.Errorf("大きすぎる (%d MB まで)", MaxInput>>20)
	}
	head := make([]byte, 64<<10)
	if f, err := os.Open(in); err == nil {
		k, _ := io.ReadFull(f, head)
		head = head[:k]
		f.Close()
	}
	kind := opt.Type
	if kind == "" {
		if kind = Sniff(head); kind == "" {
			return Result{}, fmt.Errorf("形式が分からない。--type で指定する (%s)", strings.Join(Formats, ", "))
		}
	}
	// mutool は拡張子で形式を決める
	src := in + "." + kind
	if err := os.Rename(in, src); err != nil {
		return Result{}, err
	}
	// 画像と SVG は用紙いっぱいに広げる。ほかは原寸 (A4 より大きければ縮める)。
	fit := false
	switch kind {
	case "png", "jpg", "gif", "bmp", "tiff", "svg", "cbz":
		fit = true
	}
	var imgCfg *image.Config
	if c, _, err := image.DecodeConfig(bytes.NewReader(head)); err == nil {
		imgCfg = &c
	}
	doc := src
	if kind != "pdf" {
		doc = filepath.Join(dir, "doc.pdf")
		// テキストや HTML は A4 (595x842pt) に流し込む
		cmd := exec.CommandContext(ctx, "mutool", "convert", "-W", "595", "-H", "842", "-o", doc, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			return Result{}, mutoolErr("mutool convert", &exec.ExitError{ProcessState: cmd.ProcessState, Stderr: out})
		}
		os.Remove(src)
	}
	all, err := pdfPages(ctx, doc)
	if err != nil {
		return Result{}, err
	}
	// 画像は mutool convert で 1 枚の PDF になる。大きさは画像のほうから (DPI の情報に左右されないように)
	if imgCfg != nil && len(all) == 1 {
		all[0].w, all[0].h = float64(imgCfg.Width), float64(imgCfg.Height)
	}
	pages, err := selectPages(opt.Pages, all)
	if err != nil {
		return Result{}, err
	}
	copies := max(opt.Copies, 1)
	sides := opt.Sides
	if sides == "" {
		sides = "one-sided"
	}
	duplex := sides != "one-sided"
	tumble := sides == "two-sided-short-edge"
	sheets := len(pages)
	if duplex {
		sheets = (len(pages) + 1) / 2
	}
	res := Result{Pages: len(pages), Type: kind, Sheets: sheets * copies}
	if opt.DryRun {
		res.DryRun = true
		return res, nil
	}

	p, _, err := Open(ctx)
	if err != nil {
		return Result{}, err
	}

	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(render(ctx, pw, doc, pages, fit, opt.Mono, duplex, tumble))
	}()
	req := newRequest(opPrintJob, p.URI)
	title := opt.Title
	if title == "" {
		title = "homectl"
	}
	req.add(&req.oper, tagName, "job-name", title)
	req.add(&req.oper, tagMimeType, "document-format", "image/pwg-raster")
	req.add(&req.job, tagInteger, "copies", copies)
	req.add(&req.job, tagKeyword, "sides", sides)
	req.add(&req.job, tagKeyword, "media", A4.Name)
	color := "color"
	if opt.Mono {
		color = "monochrome"
	}
	req.add(&req.job, tagKeyword, "print-color-mode", color)
	resp, err := do(ctx, p.URI, req, pr)
	pr.CloseWithError(errors.New("送信を終えた"))
	if err != nil {
		return Result{}, err
	}
	g := resp.first(tagJob)
	res.JobID, _ = g.int("job-id")
	if s, ok := g.int("job-state"); ok {
		res.State = jobStates[s]
	}
	return res, nil
}

// render は選んだページを 1 枚ずつ mutool で描き、PWG ラスタにして w に書く。
func render(ctx context.Context, w io.Writer, doc string, pages []pageBox, fit, mono, duplex, tumble bool) error {
	pw, err := newPWG(w, A4, mono, duplex, tumble, len(pages))
	if err != nil {
		return err
	}
	cs := "rgb"
	if mono {
		cs = "gray"
	}
	for i, pg := range pages {
		rot := 0
		if pg.w > pg.h*1.01 { // 横長は 90 度回して縦の用紙に
			rot = 90
		}
		// このプリンタの裏面 (pwg-raster-document-sheet-back = rotated) は、長辺とじのとき 180 度回して渡す
		if duplex && !tumble && i%2 == 1 {
			rot += 180
		}
		// -A 0: アンチエイリアスを切る。macOS の AirPrint (cupsfilter → image/urf) も白黒 2 値の縁で描くので、
		// これで Mac から刷ったときと画素の単位で揃う (縁の 1 画素の差だけ)。灰色の縁はレーザーで網点になり、文字がぼやける。
		args := []string{"draw", "-q", "-A", "0", "-F", "pnm", "-c", cs, "-w", strconv.Itoa(A4.WidthPx), "-h", strconv.Itoa(A4.HeightPx),
			"-R", strconv.Itoa(rot % 360), "-B", "64", "-o", "-"}
		if !fit {
			args = append(args, "-r", strconv.Itoa(dpi))
		}
		args = append(args, doc, strconv.Itoa(pg.num))
		cmd := exec.CommandContext(ctx, "mutool", args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return mutoolErr("mutool draw", err)
		}
		perr := pw.page(bufio.NewReaderSize(out, 64<<10))
		io.Copy(io.Discard, out)
		werr := cmd.Wait()
		if werr != nil {
			return mutoolErr(fmt.Sprintf("mutool draw (%d ページ目)", pg.num), &exec.ExitError{ProcessState: cmd.ProcessState, Stderr: stderr.Bytes()})
		}
		if perr != nil {
			return perr
		}
	}
	return pw.Flush()
}
