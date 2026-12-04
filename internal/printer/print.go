package printer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

// Formats は --type に渡せる形式。MuPDF が開けるもの。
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

// document は描ける文書。描くのは MuPDF (mupdf.go、ビルドタグ mupdf のときだけ)。
type document interface {
	Pages() ([]pageBox, error)
	// Render は num ページ目 (1 から) を rot 度回し、zoom 倍 (1 = 72dpi) で描く。
	// 描く大きさが決まったら page を呼び、返った関数に上から 1 行ずつ渡す。
	Render(num, rot int, zoom float64, gray bool, page func(w, h int) (func([]byte) error, error)) error
	Close()
}

// openDocument は MuPDF を入れてビルドしたときだけ nil でない。
var openDocument func(path string) (document, error)

// ErrNoRenderer は MuPDF なしでビルドした homectl で印刷しようとしたとき。
var ErrNoRenderer = errors.New("この homectl-printer は印刷用の MuPDF なしでビルドされている (-tags mupdf でビルドする。README の「プリンタ」)")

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
	if openDocument == nil {
		return Result{}, ErrNoRenderer
	}
	// MuPDF は拡張子で形式を決める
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
	doc, err := openDocument(src)
	if err != nil {
		return Result{}, err
	}
	defer doc.Close()
	all, err := doc.Pages()
	if err != nil {
		return Result{}, err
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

	// HOMECTL_PRINT_TO=<ファイル> なら、プリンタに送らず PWG ラスタをそのファイルに書く (確かめる用)。
	if to := os.Getenv("HOMECTL_PRINT_TO"); to != "" {
		f, err := os.Create(to)
		if err != nil {
			return Result{}, err
		}
		if err := render(f, doc, pages, fit, opt.Mono, duplex, tumble); err != nil {
			f.Close()
			return Result{}, err
		}
		return res, f.Close()
	}

	p, _, err := Open(ctx)
	if err != nil {
		return Result{}, err
	}

	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(render(pw, doc, pages, fit, opt.Mono, duplex, tumble))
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

// render は選んだページを 1 枚ずつ描き、PWG ラスタにして w に書く。
func render(w io.Writer, doc document, pages []pageBox, fit, mono, duplex, tumble bool) error {
	pw, err := newPWG(w, A4, mono, duplex, tumble, len(pages))
	if err != nil {
		return err
	}
	W, H := float64(A4.WidthPx), float64(A4.HeightPx)
	for i, pg := range pages {
		rot := 0
		pw_, ph_ := pg.w, pg.h
		if pg.w > pg.h*1.01 { // 横長は 90 度回して縦の用紙に
			rot = 90
			pw_, ph_ = pg.h, pg.w
		}
		// このプリンタの裏面 (pwg-raster-document-sheet-back = rotated) は、長辺とじのとき 180 度回して渡す
		if duplex && !tumble && i%2 == 1 {
			rot += 180
		}
		// 用紙に収まる倍率。画像などは広げ、文書は 600dpi の原寸より大きくしない。
		zoom := min(W/pw_, H/ph_)
		if !fit {
			zoom = min(zoom, dpi/72.0)
		}
		var end func() error
		err := doc.Render(pg.num, rot%360, zoom, mono, func(w, h int) (func([]byte) error, error) {
			row, e, err := pw.begin(w, h)
			end = e
			return row, err
		})
		if err != nil {
			return err
		}
		if err := end(); err != nil {
			return err
		}
	}
	return pw.Flush()
}
