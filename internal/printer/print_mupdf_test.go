//go:build mupdf

package printer

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestPrintEndToEnd は偽の IPP プリンタに印刷して、届いた PWG を読む (MuPDF を入れたビルドだけ)。
// PWG_PNG_DIR を渡すと、届いたページを縮小した PNG をそこに書く (目で確かめる用)。
func TestPrintEndToEnd(t *testing.T) {
	var got []byte
	var gotHead *response
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		op := binary.BigEndian.Uint16(b[2:4])
		end := attrsEnd(b)
		resp := []byte{2, 0, 0, 0, b[4], b[5], b[6], b[7], tagOperation}
		switch op {
		case opGetPrinterAttr:
			resp = append(resp, tagPrinter, tagEnum, 0, 13)
			resp = append(resp, "printer-state"...)
			resp = append(resp, 0, 4, 0, 0, 0, 3)
		case opPrintJob:
			gotHead, _ = decode(b[:end+1])
			got = b[end+1:]
			resp = append(resp, tagJob, tagInteger, 0, 6)
			resp = append(resp, "job-id"...)
			resp = append(resp, 0, 4, 0, 0, 0, 7)
		}
		resp = append(resp, tagEnd)
		w.Header().Set("Content-Type", "application/ipp")
		w.Write(resp)
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("HOMECTL_CONF", dir+"/c.json")
	os.WriteFile(dir+"/c.json", []byte(`{"printer":{"uri":"ipp`+strings.TrimPrefix(srv.URL, "http")+`/ipp/print"}}`), 0o600)

	long := "日本語のテキスト。\n"
	for i := 0; i < 120; i++ {
		long += fmt.Sprintf("%d 行目 line\n", i)
	}
	svg := `<svg xmlns="http://www.w3.org/2000/svg" width="800" height="400"><rect width="800" height="400" fill="red"/><circle cx="100" cy="100" r="80" fill="blue"/></svg>`
	cases := []struct {
		name  string
		in    string
		opt   Options
		pages int
		typ   string
	}{
		{"txt", long, Options{Sides: "two-sided-long-edge"}, 3, "txt"},
		{"svg", svg, Options{}, 1, "svg"},
		{"html-mono", "<!DOCTYPE html><h1>見出し</h1><p>段落</p>", Options{Mono: true, Copies: 2}, 1, "html"},
	}
	for _, c := range cases {
		got = nil
		res, err := Print(context.Background(), strings.NewReader(c.in), c.opt)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if res.JobID != 7 || res.Type != c.typ || res.Pages != c.pages {
			t.Fatalf("%s: %+v", c.name, res)
		}
		if gotHead.first(tagOperation).str("document-format") != "image/pwg-raster" {
			t.Fatalf("%s: format", c.name)
		}
		pages, ws, hs, bpps, _ := decodePWG(t, got)
		if len(pages) != c.pages || ws[0] != 4960 || hs[0] != 7016 || (bpps[0] == 1) != c.opt.Mono {
			t.Fatalf("%s: %d pages %v %v %v", c.name, len(pages), ws, hs, bpps)
		}
		t.Logf("%s: %d bytes", c.name, len(got))
		if out := os.Getenv("PWG_PNG_DIR"); out != "" {
			for i, px := range pages {
				writeThumb(t, fmt.Sprintf("%s/%s-%d.png", out, c.name, i+1), px, ws[i], hs[i], bpps[i])
			}
		}
	}
}

func writeThumb(t *testing.T, path string, px []byte, w, h, bpp int) {
	const s = 8
	img := image.NewRGBA(image.Rect(0, 0, w/s, h/s))
	for y := 0; y < h/s; y++ {
		for x := 0; x < w/s; x++ {
			i := ((y*s)*w + x*s) * bpp
			if bpp == 1 {
				img.Set(x, y, color.RGBA{px[i], px[i], px[i], 255})
			} else {
				img.Set(x, y, color.RGBA{px[i], px[i+1], px[i+2], 255})
			}
		}
	}
	f, _ := os.Create(path)
	defer f.Close()
	png.Encode(f, img)
}

// attrsEnd は IPP 要求の属性の終わり (end-of-attributes タグ) の位置。
func attrsEnd(b []byte) int {
	p := 8
	for p < len(b) {
		tag := b[p]
		if tag == tagEnd {
			return p
		}
		p++
		if tag < 0x10 {
			continue
		}
		nl := int(binary.BigEndian.Uint16(b[p:]))
		p += 2 + nl
		vl := int(binary.BigEndian.Uint16(b[p:]))
		p += 2 + vl
	}
	return len(b)
}
