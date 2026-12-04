//go:build mupdf

package printer

// MuPDF (C) を cgo で静的リンクして描く。MuPDF はこのリポジトリに含めない。ビルドする側で
// ヘッダとライブラリ (libmupdf.a・libmupdf-third.a) を用意し、CGO_CFLAGS=-I<include> と
// CGO_LDFLAGS=-L<build/release> を渡して `-tags mupdf` でビルドする (Makefile の pi-mupdf)。
// MuPDF は AGPL-3.0。リンクしたバイナリを配るなら、その条件に従うこと。

/*
#cgo LDFLAGS: -lmupdf -lmupdf-third -lm
#include <mupdf/fitz.h>
#include <stdio.h>
#include <stdlib.h>

typedef struct {
	fz_context *ctx;
	fz_document *doc;
	char err[512];
} hm_doc;

typedef struct {
	fz_display_list *list;
	fz_matrix ctm;
	fz_irect bbox;
} hm_page;

static void hm_seterr(hm_doc *d) {
	snprintf(d->err, sizeof d->err, "%s", fz_caught_message(d->ctx));
}

static hm_doc *hm_open(const char *path, float w, float h, float em) {
	hm_doc *d = calloc(1, sizeof *d);
	if (!d)
		return NULL;
	d->ctx = fz_new_context(NULL, NULL, 16 << 20);
	if (!d->ctx) {
		snprintf(d->err, sizeof d->err, "MuPDF を始められない");
		return d;
	}
	fz_try(d->ctx) {
		fz_register_document_handlers(d->ctx);
		// アンチエイリアスを切る。macOS の AirPrint (cupsfilter → image/urf) も白黒 2 値の縁で描くので、
		// Mac から刷ったときと画素の単位で揃う。灰色の縁はレーザーで網点になり、文字がぼやける。
		fz_set_aa_level(d->ctx, 0);
		d->doc = fz_open_document(d->ctx, path);
		if (fz_is_document_reflowable(d->ctx, d->doc))
			fz_layout_document(d->ctx, d->doc, w, h, em);
	}
	fz_catch(d->ctx) {
		hm_seterr(d);
	}
	return d;
}

static void hm_close(hm_doc *d) {
	if (!d)
		return;
	if (d->ctx) {
		fz_drop_document(d->ctx, d->doc);
		fz_drop_context(d->ctx);
	}
	free(d);
}

static int hm_count(hm_doc *d) {
	int n = -1;
	fz_try(d->ctx) n = fz_count_pages(d->ctx, d->doc);
	fz_catch(d->ctx) hm_seterr(d);
	return n;
}

static int hm_bounds(hm_doc *d, int i, float *w, float *h) {
	fz_page *p = NULL;
	int ok = 0;
	fz_var(p);
	fz_try(d->ctx) {
		p = fz_load_page(d->ctx, d->doc, i);
		fz_rect r = fz_bound_page(d->ctx, p);
		*w = r.x1 - r.x0;
		*h = r.y1 - r.y0;
		ok = 1;
	}
	fz_always(d->ctx) fz_drop_page(d->ctx, p);
	fz_catch(d->ctx) hm_seterr(d);
	return ok;
}

static int hm_prepare(hm_doc *d, int i, int rot, float zoom, hm_page *pg) {
	fz_page *p = NULL;
	int ok = 0;
	fz_var(p);
	pg->list = NULL;
	fz_try(d->ctx) {
		p = fz_load_page(d->ctx, d->doc, i);
		pg->list = fz_new_display_list_from_page(d->ctx, p);
		pg->ctm = fz_pre_rotate(fz_scale(zoom, zoom), rot);
		pg->bbox = fz_round_rect(fz_transform_rect(fz_bound_page(d->ctx, p), pg->ctm));
		ok = 1;
	}
	fz_always(d->ctx) fz_drop_page(d->ctx, p);
	fz_catch(d->ctx) hm_seterr(d);
	return ok;
}

static void hm_release(hm_doc *d, hm_page *pg) {
	fz_drop_display_list(d->ctx, pg->list);
	pg->list = NULL;
}

// hm_band は bbox の上から y0 行目から rows 行を buf (白で埋めた幅 x rows x n) に描く。
static int hm_band(hm_doc *d, hm_page *pg, int y0, int rows, int gray, unsigned char *buf) {
	fz_pixmap *pix = NULL;
	fz_device *dev = NULL;
	int ok = 0;
	fz_var(pix);
	fz_var(dev);
	fz_irect b = pg->bbox;
	b.y0 = pg->bbox.y0 + y0;
	b.y1 = b.y0 + rows;
	fz_try(d->ctx) {
		fz_colorspace *cs = gray ? fz_device_gray(d->ctx) : fz_device_rgb(d->ctx);
		pix = fz_new_pixmap_with_bbox_and_data(d->ctx, cs, b, NULL, 0, buf);
		fz_clear_pixmap_with_value(d->ctx, pix, 255);
		dev = fz_new_draw_device(d->ctx, fz_identity, pix);
		fz_run_display_list(d->ctx, pg->list, dev, pg->ctm, fz_rect_from_irect(b), NULL);
		fz_close_device(d->ctx, dev);
		ok = 1;
	}
	fz_always(d->ctx) {
		fz_drop_device(d->ctx, dev);
		fz_drop_pixmap(d->ctx, pix);
	}
	fz_catch(d->ctx) hm_seterr(d);
	return ok;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

func init() { openDocument = openMuPDF }

type mupdfDoc struct {
	d *C.hm_doc
}

func (m *mupdfDoc) err(what string) error {
	return fmt.Errorf("%s: %s", what, C.GoString(&m.d.err[0]))
}

// openMuPDF は文書を開く。テキストや HTML は A4 (595x842pt) に流し込む。
func openMuPDF(path string) (document, error) {
	cp := C.CString(path)
	defer C.free(unsafe.Pointer(cp))
	d := C.hm_open(cp, 595, 842, 11)
	if d == nil {
		return nil, errors.New("MuPDF: メモリが足りない")
	}
	m := &mupdfDoc{d}
	if d.doc == nil {
		err := m.err("開けない")
		C.hm_close(d)
		return nil, err
	}
	return m, nil
}

func (m *mupdfDoc) Close() { C.hm_close(m.d) }

func (m *mupdfDoc) Pages() ([]pageBox, error) {
	n := int(C.hm_count(m.d))
	if n < 0 {
		return nil, m.err("ページを数えられない")
	}
	out := make([]pageBox, 0, n)
	for i := 0; i < n; i++ {
		var w, h C.float
		if C.hm_bounds(m.d, C.int(i), &w, &h) == 0 {
			return nil, m.err(fmt.Sprintf("%d ページ目を読めない", i+1))
		}
		out = append(out, pageBox{num: i + 1, w: float64(w), h: float64(h)})
	}
	return out, nil
}

const band = 64

func (m *mupdfDoc) Render(num, rot int, zoom float64, gray bool, page func(w, h int) (func([]byte) error, error)) error {
	var pg C.hm_page
	if C.hm_prepare(m.d, C.int(num-1), C.int(rot), C.float(zoom), &pg) == 0 {
		return m.err(fmt.Sprintf("%d ページ目を描けない", num))
	}
	defer C.hm_release(m.d, &pg)
	w := int(pg.bbox.x1 - pg.bbox.x0)
	h := int(pg.bbox.y1 - pg.bbox.y0)
	row, err := page(w, h)
	if err != nil {
		return err
	}
	bpp, g := 3, C.int(0)
	if gray {
		bpp, g = 1, 1
	}
	stride := w * bpp
	buf := C.malloc(C.size_t(stride * band))
	if buf == nil {
		return errors.New("MuPDF: メモリが足りない")
	}
	defer C.free(buf)
	mem := unsafe.Slice((*byte)(buf), stride*band)
	for y := 0; y < h; y += band {
		rows := min(band, h-y)
		if C.hm_band(m.d, &pg, C.int(y), C.int(rows), g, (*C.uchar)(buf)) == 0 {
			return m.err(fmt.Sprintf("%d ページ目を描けない", num))
		}
		for r := 0; r < rows; r++ {
			if err := row(mem[r*stride : (r+1)*stride]); err != nil {
				return err
			}
		}
	}
	return nil
}
