package printer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// decodePWG は PWG ラスタを読み、ページごとに (幅, 高さ, bpp, 画素) を返す。
func decodePWG(t *testing.T, b []byte) (pages [][]byte, ws, hs, bpps []int, headers [][]byte) {
	t.Helper()
	if string(b[:4]) != "RaS2" {
		t.Fatalf("sync %q", b[:4])
	}
	p := 4
	for p < len(b) {
		h := b[p : p+1796]
		p += 1796
		w := int(binary.BigEndian.Uint32(h[372:]))
		ht := int(binary.BigEndian.Uint32(h[376:]))
		bpp := int(binary.BigEndian.Uint32(h[388:])) / 8
		bpl := int(binary.BigEndian.Uint32(h[392:]))
		if bpl != w*bpp {
			t.Fatalf("BytesPerLine %d != %d", bpl, w*bpp)
		}
		img := make([]byte, 0, w*ht*bpp)
		for y := 0; y < ht; {
			rep := int(b[p]) + 1
			p++
			line := make([]byte, 0, bpl)
			for len(line) < bpl {
				c := int(b[p])
				p++
				switch {
				case c < 128:
					px := b[p : p+bpp]
					p += bpp
					for i := 0; i <= c; i++ {
						line = append(line, px...)
					}
				case c == 128:
					for len(line) < bpl {
						line = append(line, 0xff)
					}
				default:
					n := 257 - c
					line = append(line, b[p:p+n*bpp]...)
					p += n * bpp
				}
			}
			if len(line) != bpl {
				t.Fatalf("line overflow %d", len(line))
			}
			for i := 0; i < rep; i++ {
				img = append(img, line...)
			}
			y += rep
		}
		pages = append(pages, img)
		ws, hs, bpps, headers = append(ws, w), append(hs, ht), append(bpps, bpp), append(headers, h)
	}
	return
}

func pnm(magic string, w, h int, px []byte) []byte {
	return append([]byte(fmt.Sprintf("%s\n%d %d\n255\n", magic, w, h)), px...)
}

func TestPWGRoundTrip(t *testing.T) {
	m := Media{"test", 72, 72, 40, 30}
	for _, gray := range []bool{true, false} {
		bpp, magic := 3, "P6"
		if gray {
			bpp, magic = 1, "P5"
		}
		w, h := 33, 21
		px := make([]byte, w*h*bpp)
		r := rand.New(rand.NewSource(1))
		for i := range px {
			px[i] = byte(r.Intn(3) * 100) // 同じ値が続くところと続かないところが混ざる
		}
		copy(px[w*bpp*5:w*bpp*6], px[w*bpp*4:w*bpp*5]) // 同じ行
		var out bytes.Buffer
		pw, _ := newPWG(&out, m, gray, false, false, 2)
		for i := 0; i < 2; i++ {
			if err := pw.page(bufio.NewReader(bytes.NewReader(pnm(magic, w, h, px)))); err != nil {
				t.Fatal(err)
			}
		}
		pw.Flush()
		pages, ws, hs, _, _ := decodePWG(t, out.Bytes())
		if len(pages) != 2 || ws[0] != 40 || hs[0] != 30 {
			t.Fatalf("pages %d %v %v", len(pages), ws, hs)
		}
		offX, offY := (40-w)/2, (30-h)/2
		for y := 0; y < 30; y++ {
			for x := 0; x < 40; x++ {
				got := pages[1][(y*40+x)*bpp : (y*40+x+1)*bpp]
				want := bytes.Repeat([]byte{0xff}, bpp)
				if x >= offX && x < offX+w && y >= offY && y < offY+h {
					i := ((y-offY)*w + x - offX) * bpp
					want = px[i : i+bpp]
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("gray=%v (%d,%d) %v != %v", gray, x, y, got, want)
				}
			}
		}
	}
}

// TestAgainstMutool は mutool があるとき (Linux のコンテナなど) だけ。mutool の PWG を同じ読み方で読めること
// (= 読み方が正しいこと) と、自分の PWG のヘッダの主な欄が mutool と同じことを確かめる。
func TestAgainstMutool(t *testing.T) {
	if _, err := exec.LookPath("mutool"); err != nil {
		t.Skip("mutool が無い")
	}
	dir := t.TempDir()
	html := dir + "/a.html"
	os.WriteFile(html, []byte("<h1>見出し</h1><p>日本語のテスト。Hello</p>"), 0o644)
	pdf := dir + "/a.pdf"
	if out, err := exec.Command("mutool", "convert", "-W", "595", "-H", "842", "-o", pdf, html).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	ref, err := exec.Command("mutool", "draw", "-q", "-F", "pwg", "-c", "rgb", "-r", "600", "-o", "-", pdf, "1").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command("mutool", "draw", "-q", "-F", "pnm", "-c", "rgb", "-r", "600", "-o", "-", pdf, "1").Output()
	if err != nil {
		t.Fatal(err)
	}
	pages, ws, hs, _, hdrs := decodePWG(t, ref)
	br := bufio.NewReader(bytes.NewReader(raw))
	_, w, h, err := readPNMHeader(br)
	if err != nil {
		t.Fatal(err)
	}
	rest := make([]byte, w*h*3)
	if n, _ := io.ReadFull(br, rest); n != len(rest) {
		t.Fatalf("short pnm")
	}
	if ws[0] != w || hs[0] != h || !bytes.Equal(pages[0], rest) {
		t.Fatalf("mutool の PWG を読み違えた (%dx%d vs %dx%d)", ws[0], hs[0], w, h)
	}
	var mine bytes.Buffer
	pw, _ := newPWG(&mine, A4, false, false, false, 1)
	if err := pw.page(bufio.NewReader(bytes.NewReader(raw))); err != nil {
		t.Fatal(err)
	}
	pw.Flush()
	_, _, _, _, mh := decodePWG(t, mine.Bytes())
	for _, off := range []int{276, 280, 384, 388, 396, 400} {
		a, b := binary.BigEndian.Uint32(hdrs[0][off:]), binary.BigEndian.Uint32(mh[0][off:])
		if off == 0 {
			if string(hdrs[0][:9]) != string(mh[0][:9]) {
				t.Fatalf("PwgRaster")
			}
			continue
		}
		if a != b {
			t.Errorf("header @%d mutool=%d mine=%d", off, a, b)
		}
	}
	t.Logf("mutool %dx%d, mine %d bytes, mutool %d bytes", w, h, mine.Len(), len(ref))
}

// TestPrintEndToEnd は偽の IPP プリンタに印刷して、届いた PWG を読む (mutool があるときだけ)。
// PWG_PNG_DIR を渡すと、届いたページを縮小した PNG をそこに書く (目で確かめる用)。
func TestPrintEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("mutool"); err != nil {
		t.Skip("mutool が無い")
	}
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
