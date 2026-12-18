package main

// 편집한 악보 배치를 한글 문서(HWPX)로 만들기 (1.4.0)
//
// PDF 와 같은 배치 정보(PrintSpec, mm)를 받아서, 쪽마다 그림을 '종이 기준 절대 위치'로 놓아요.
//   · 악보 · 곡 제목 · 쪽 번호 · 여백 글자 · 글자 상자 = 그림 하나씩 (한글에서 옮기거나 크기를 바꿀 수 있어요)
//   · 칸 사이 구분선 = 회색 막대 그림
//   · 자르기 · 칸 밖 가림 · 휴대폰 사진 회전(EXIF)은 미리 반영해서 넣어요 (한글마다 다르게 보이지 않게)
//   · 용지(A4/A3)가 편집 화면과 다르면 모양 그대로 비율만 줄이거나 키워요 (A 용지는 가로세로 비율이 같아요)
//   · 한글의 쪽 여백은 내용이 차지한 자리에 맞춰 자동으로 정해요 (내용이 여백 밖으로 밀리지 않게)
//
// 파일 구조(OWPML)는 python-hwpx(Apache-2.0)의 Skeleton.hwpx 와 그 라이브러리가 만든 그림 문서를 참고했어요.
// hwpxskel/header.xml = 그 기본 서식 그대로 (NOTICE 참고).

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

//go:embed hwpxskel/header.xml
var hwpxHeader []byte

const hwpPerMM = 7200.0 / 25.4

// A 용지 (세로 기준 mm)
var hwpxPapers = map[string][2]float64{"A4": {210, 297}, "A3": {297, 420}}

type hwpxBin struct {
	id   string // BIN0001
	ext  string // jpg | png
	data []byte
}

type hwpxPic struct {
	bin        string
	x, y, w, h float64 // mm (내보낼 용지 기준)
	text       *hwpxText
}

// hwpxText: 진짜 글자로 넣는 글상자 (1.4.1)
type hwpxText struct {
	lines  []string
	charPr int
	paraPr int
	bg     bool
	padX   float64 // mm
	center bool    // 위아래 가운데
}

type hwpxRect struct{ x, y, w, h float64 }

func (r hwpxRect) empty() bool { return r.w <= 0.01 || r.h <= 0.01 }

func rectOf(v []float64) hwpxRect { return hwpxRect{v[0], v[1], v[2], v[3]} }

func intersect(a, b hwpxRect) hwpxRect {
	x0, y0 := math.Max(a.x, b.x), math.Max(a.y, b.y)
	x1, y1 := math.Min(a.x+a.w, b.x+b.w), math.Min(a.y+a.h, b.y+b.h)
	return hwpxRect{x0, y0, x1 - x0, y1 - y0}
}

// hwpxFit: 편집 화면 용지(W×H) → 내보낼 용지. 비율 그대로(k) 줄이거나 키우고 가운데에 놓아요.
func hwpxFit(W, H float64, paper string) (tw, th, k, ox, oy float64) {
	p, ok := hwpxPapers[paper]
	if !ok {
		p = hwpxPapers["A4"]
	}
	tw, th = p[0], p[1]
	if W > H { // 가로
		tw, th = th, tw
	}
	k = math.Min(tw/W, th/H)
	ox, oy = (tw-W*k)/2, (th-H*k)/2
	return
}

// orientedAt returns the stored pixel for displayed (dx, dy) of an image with EXIF orientation o.
func orientedSrc(o, w, h, dx, dy int) (int, int) {
	switch o {
	case 2:
		return w - 1 - dx, dy
	case 3:
		return w - 1 - dx, h - 1 - dy
	case 4:
		return dx, h - 1 - dy
	case 5:
		return dy, dx
	case 6:
		return dy, h - 1 - dx
	case 7:
		return w - 1 - dy, h - 1 - dx
	case 8:
		return w - 1 - dy, dx
	}
	return dx, dy
}

func imageKind(b []byte) string {
	switch {
	case len(b) > 3 && b[0] == 0xFF && b[1] == 0xD8:
		return "jpg"
	case len(b) > 8 && string(b[1:4]) == "PNG":
		return "png"
	case len(b) > 6 && string(b[:3]) == "GIF":
		return "gif"
	}
	return ""
}

// hwpxImage: 그림 파일(b)을 box(그림 전체 자리) 중 vis(보이는 부분)만 남기고, 회전(EXIF)을 반영해서
// 한글에 넣을 JPEG/PNG 로 바꿔요. 자르거나 돌릴 게 없으면 원본 그대로(화질 그대로) 넣어요.
func hwpxImage(b []byte, box, vis hwpxRect) ([]byte, string, error) {
	kind := imageKind(b)
	if kind == "" {
		return nil, "", errors.New("그림 형식을 알 수 없어요")
	}
	orient := 1
	if kind == "jpg" {
		orient = exifOrientation(b)
	}
	const eps = 0.02 // mm
	full := math.Abs(vis.x-box.x) < eps && math.Abs(vis.y-box.y) < eps && math.Abs(vis.w-box.w) < eps && math.Abs(vis.h-box.h) < eps
	if full && orient == 1 && kind != "gif" {
		return b, kind, nil
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, "", fmt.Errorf("그림을 읽지 못했어요: %v", err)
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dw, dh := sw, sh // 돌린 뒤 크기
	if orient >= 5 {
		dw, dh = sh, sw
	}
	// 보이는 부분 (돌린 그림의 픽셀)
	fx0 := (vis.x - box.x) / box.w
	fy0 := (vis.y - box.y) / box.h
	fx1 := (vis.x + vis.w - box.x) / box.w
	fy1 := (vis.y + vis.h - box.y) / box.h
	px0 := clampInt(int(math.Floor(fx0*float64(dw)+0.0001)), 0, dw-1)
	py0 := clampInt(int(math.Floor(fy0*float64(dh)+0.0001)), 0, dh-1)
	px1 := clampInt(int(math.Ceil(fx1*float64(dw)-0.0001)), px0+1, dw)
	py1 := clampInt(int(math.Ceil(fy1*float64(dh)-0.0001)), py0+1, dh)
	cw, ch := px1-px0, py1-py0

	n, ok := src.(*image.NRGBA)
	if !ok || n.Rect.Min != (image.Point{}) {
		n = image.NewNRGBA(image.Rect(0, 0, sw, sh))
		draw.Draw(n, n.Rect, src, sb.Min, draw.Src)
	}
	out := image.NewNRGBA(image.Rect(0, 0, cw, ch))
	opaque := true
	for y := 0; y < ch; y++ {
		for x := 0; x < cw; x++ {
			sx, sy := orientedSrc(orient, sw, sh, px0+x, py0+y)
			si := sy*n.Stride + sx*4
			di := y*out.Stride + x*4
			copy(out.Pix[di:di+4], n.Pix[si:si+4])
			if n.Pix[si+3] != 255 {
				opaque = false
			}
		}
	}
	var buf bytes.Buffer
	if kind == "jpg" && opaque {
		if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 95}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "jpg", nil
	}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, out); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "png", nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// solidPNG: 구분선용 단색 그림
func solidPNG(gray float64) []byte {
	g := uint8(math.Round(math.Max(0, math.Min(1, gray)) * 255))
	im := image.NewGray(image.Rect(0, 0, 8, 8))
	for i := range im.Pix {
		im.Pix[i] = g
	}
	var buf bytes.Buffer
	png.Encode(&buf, im)
	return buf.Bytes()
}

// buildHWPX writes the whole .hwpx (zip). paper = "A4" | "A3" (방향은 편집 화면 그대로).
func buildHWPX(spec *PrintSpec, paper string, resolve func(id string, p int) ([]byte, error)) ([]byte, int, error) {
	if spec.W < 20 || spec.H < 20 || spec.W > 2000 || spec.H > 2000 {
		return nil, 0, errors.New("용지 크기가 이상해요")
	}
	if len(spec.Pages) == 0 {
		return nil, 0, errors.New("내보낼 페이지가 없어요")
	}
	if len(spec.Pages) > 500 {
		return nil, 0, errors.New("페이지가 너무 많아요")
	}
	tw, th, k, ox, oy := hwpxFit(spec.W, spec.H, paper)
	conv := func(r hwpxRect) hwpxRect { return hwpxRect{r.x*k + ox, r.y*k + oy, r.w * k, r.h * k} }

	var bins []*hwpxBin
	binBySum := map[[20]byte]*hwpxBin{}
	addBin := func(data []byte, ext string) string {
		sum := sha1.Sum(data)
		if b, ok := binBySum[sum]; ok {
			return b.id
		}
		b := &hwpxBin{id: fmt.Sprintf("BIN%04d", len(bins)+1), ext: ext, data: data}
		bins = append(bins, b)
		binBySum[sum] = b
		return b.id
	}
	srcCache := map[string][]byte{}
	hdr := newHwpxHeader()
	pages := make([][]hwpxPic, len(spec.Pages))
	// 여백을 정할 때 볼 자리: 악보(칸이 있는 그림)만. 쪽 번호 · 여백 글자는 원래 여백 안에 있어서 빼요.
	type box struct {
		r   hwpxRect
		set bool
	}
	var sheets, all box
	grow := func(b *box, r hwpxRect) {
		if !b.set {
			b.r, b.set = r, true
			return
		}
		x0, y0 := math.Min(b.r.x, r.x), math.Min(b.r.y, r.y)
		x1, y1 := math.Max(b.r.x+b.r.w, r.x+r.w), math.Max(b.r.y+b.r.h, r.y+r.h)
		b.r = hwpxRect{x0, y0, x1 - x0, y1 - y0}
	}
	paperRect := hwpxRect{0, 0, spec.W, spec.H}
	for pi, pg := range spec.Pages {
		if len(pg.Ops) > 2000 {
			return nil, 0, errors.New("한 쪽에 넣을 것이 너무 많아요")
		}
		for _, op := range pg.Ops {
			switch op.Type {
			case "image":
				if !validRect(op.Box) {
					continue
				}
				if op.Text != nil && len(op.Text.Lines) > 0 && strings.TrimSpace(strings.Join(op.Text.Lines, "")) != "" {
					// 글자 = 한글의 글상자 (글꼴 · 크기 · 굵기 · 색 · 정렬 · 줄 간격 그대로, 글꼴만 함초롬돋움)
					t := op.Text
					r := conv(rectOf(op.Box))
					size := t.Size * k
					if size <= 0 {
						size = 4 * k
					}
					multi := len(t.Lines) > 1
					pct := 100
					if multi && t.Lh > 0 && t.Size > 0 {
						pct = clampInt(int(math.Round(t.Lh/t.Size*100)), 80, 400)
					}
					// 한글 글꼴이 조금 더 넓을 수 있어서 글상자를 정렬 반대쪽으로 조금 넓혀요 (그래도 넘치면 자간을 줄여 한 줄 유지)
					slack := math.Max(3, r.w*0.08)
					switch t.Align {
					case "right":
						r.x -= slack
						r.w += slack
					case "center":
						r.x -= slack / 2
						r.w += slack
					default:
						r.w += slack
					}
					if t.Bg { // 흰 바탕은 원래 크기 그대로
						r = conv(rectOf(op.Box))
					}
					ht := &hwpxText{lines: t.Lines, padX: t.Pad * k, bg: t.Bg, center: true,
						charPr: hdr.charPr(size, t.Wt >= 600, t.Color), paraPr: hdr.paraPr(t.Align, pct)}
					pages[pi] = append(pages[pi], hwpxPic{text: ht, x: r.x, y: r.y, w: r.w, h: r.h})
					continue
				}
				box := rectOf(op.Box)
				vis := box
				if op.Clip != nil {
					if !validRect(op.Clip) {
						continue
					}
					vis = intersect(box, rectOf(op.Clip))
				}
				vis = intersect(vis, paperRect) // 종이 밖은 어차피 안 보여요
				if vis.empty() {
					continue
				}
				var b []byte
				if op.Data != "" {
					d, err := base64.StdEncoding.DecodeString(op.Data)
					if err != nil {
						return nil, 0, errors.New("화면이 보낸 그림을 읽지 못했어요")
					}
					b = d
				} else {
					key := fmt.Sprintf("%s#%d", op.ID, op.P)
					if c, ok := srcCache[key]; ok {
						b = c
					} else {
						d, err := resolve(op.ID, op.P)
						if err != nil {
							return nil, 0, err
						}
						srcCache[key] = d
						b = d
					}
				}
				data, ext, err := hwpxImage(b, box, vis)
				if err != nil {
					return nil, 0, err
				}
				r := conv(vis)
				pages[pi] = append(pages[pi], hwpxPic{bin: addBin(data, ext), x: r.x, y: r.y, w: r.w, h: r.h})
				grow(&all, r)
				if op.Clip != nil {
					grow(&sheets, r)
				}
			case "line":
				if len(op.Line) != 4 {
					continue
				}
				wd := op.Width
				if wd <= 0 {
					wd = 0.25
				}
				x1, y1, x2, y2 := op.Line[0], op.Line[1], op.Line[2], op.Line[3]
				var lr hwpxRect
				if math.Abs(x1-x2) < 0.01 {
					lr = hwpxRect{x1 - wd/2, math.Min(y1, y2), wd, math.Abs(y2 - y1)}
				} else if math.Abs(y1-y2) < 0.01 {
					lr = hwpxRect{math.Min(x1, x2), y1 - wd/2, math.Abs(x2 - x1), wd}
				} else {
					continue // 비스듬한 선은 없어요
				}
				if lr.empty() {
					continue
				}
				gray := op.Gray
				if gray == 0 {
					gray = 0.62
				}
				r := conv(lr)
				pages[pi] = append(pages[pi], hwpxPic{bin: addBin(solidPNG(gray), "png"), x: r.x, y: r.y, w: r.w, h: r.h})
			}
		}
	}
	// 여백: 악보가 차지한 자리 바깥쪽 중 가장 좁은 곳에 맞춰 네 방향 모두 같게 (0.5mm 단위, 최대 30mm)
	//       → 편집 화면의 여백(용지를 바꾸면 그 비율만큼)과 같아져요. 그림은 종이 기준 자리라 여백과 상관없이 그대로 보여요.
	margin := 10.0 * k
	b := sheets
	if !b.set {
		b = all
	}
	if b.set {
		m := math.Min(math.Min(b.r.x, b.r.y), math.Min(tw-(b.r.x+b.r.w), th-(b.r.y+b.r.h)))
		margin = m
	}
	margin = math.Max(0, math.Min(30, math.Floor(margin*2)/2))
	return writeHWPX(spec.Name, tw, th, margin, pages, bins, hdr.xml())
}

// ── 머리 정보(header.xml)에 글자 모양 · 문단 모양 더하기 ──
type hwpxHeaderB struct {
	chars     []string
	paras     []string
	charIDs   map[string]int
	paraIDs   map[string]int
	charStart int
	paraStart int
}

var itemCntRe = func(tag string) *regexp.Regexp {
	return regexp.MustCompile(`<hh:` + tag + ` itemCnt="(\d+)"`)
}

func newHwpxHeader() *hwpxHeaderB {
	h := &hwpxHeaderB{charIDs: map[string]int{}, paraIDs: map[string]int{}}
	if m := itemCntRe("charProperties").FindSubmatch(hwpxHeader); m != nil {
		h.charStart, _ = strconv.Atoi(string(m[1]))
	}
	if m := itemCntRe("paraProperties").FindSubmatch(hwpxHeader); m != nil {
		h.paraStart, _ = strconv.Atoi(string(m[1]))
	}
	return h
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// charPr: 크기(mm) · 굵게 · 색. 글꼴 = 함초롬돋움(머리 정보의 글꼴 0번, 한글이 있는 곳이면 어디나 있어요)
func (h *hwpxHeaderB) charPr(sizeMM float64, bold bool, color string) int {
	height := clampInt(int(math.Round(sizeMM*72/25.4*100)), 100, 409600) // 1/100 pt
	if !hexColor.MatchString(color) {
		color = "#1B1A2B"
	}
	color = strings.ToUpper(color)
	key := fmt.Sprintf("%d|%v|%s", height, bold, color)
	if id, ok := h.charIDs[key]; ok {
		return id
	}
	id := h.charStart + len(h.chars)
	b := ""
	if bold {
		b = "<hh:bold/>"
	}
	h.chars = append(h.chars, fmt.Sprintf(`<hh:charPr id="%d" height="%d" textColor="%s" shadeColor="none" useFontSpace="0" useKerning="0" symMark="NONE" borderFillIDRef="2">`+
		`<hh:fontRef hangul="0" latin="0" hanja="0" japanese="0" other="0" symbol="0" user="0"/>`+
		`<hh:ratio hangul="100" latin="100" hanja="100" japanese="100" other="100" symbol="100" user="100"/>`+
		`<hh:spacing hangul="0" latin="0" hanja="0" japanese="0" other="0" symbol="0" user="0"/>`+
		`<hh:relSz hangul="100" latin="100" hanja="100" japanese="100" other="100" symbol="100" user="100"/>`+
		`<hh:offset hangul="0" latin="0" hanja="0" japanese="0" other="0" symbol="0" user="0"/>%s`+
		`<hh:underline type="NONE" shape="SOLID" color="#000000"/><hh:strikeout shape="NONE" color="#000000"/><hh:outline type="NONE"/>`+
		`<hh:shadow type="NONE" color="#C0C0C0" offsetX="10" offsetY="10"/></hh:charPr>`, id, height, color, b))
	h.charIDs[key] = id
	return id
}

// paraPr: 정렬 · 줄 간격(%) · 넘치면 자간을 줄여 한 줄 유지(SQUEEZE)
func (h *hwpxHeaderB) paraPr(align string, pct int) int {
	al := map[string]string{"center": "CENTER", "right": "RIGHT"}[align]
	if al == "" {
		al = "LEFT"
	}
	key := fmt.Sprintf("%s|%d", al, pct)
	if id, ok := h.paraIDs[key]; ok {
		return id
	}
	id := h.paraStart + len(h.paras)
	margin := `<hh:margin><hc:intent value="0" unit="HWPUNIT"/><hc:left value="0" unit="HWPUNIT"/><hc:right value="0" unit="HWPUNIT"/><hc:prev value="0" unit="HWPUNIT"/><hc:next value="0" unit="HWPUNIT"/></hh:margin>`
	ls := fmt.Sprintf(`<hh:lineSpacing type="PERCENT" value="%d" unit="HWPUNIT"/>`, pct)
	h.paras = append(h.paras, fmt.Sprintf(`<hh:paraPr id="%d" tabPrIDRef="0" condense="0" fontLineHeight="0" snapToGrid="0" suppressLineNumbers="0" checked="0" textDir="LTR">`+
		`<hh:align horizontal="%s" vertical="BASELINE"/><hh:heading type="NONE" idRef="0" level="0"/>`+
		`<hh:breakSetting breakLatinWord="KEEP_WORD" breakNonLatinWord="KEEP_WORD" widowOrphan="0" keepWithNext="0" keepLines="0" pageBreakBefore="0" lineWrap="SQUEEZE"/>`+
		`<hh:autoSpacing eAsianEng="0" eAsianNum="0"/>`+
		`<hp:switch><hp:case hp:required-namespace="http://www.hancom.co.kr/hwpml/2016/HwpUnitChar">%s%s</hp:case><hp:default>%s%s</hp:default></hp:switch>`+
		`<hh:border borderFillIDRef="2" offsetLeft="0" offsetRight="0" offsetTop="0" offsetBottom="0" connect="0" ignoreMargin="0"/></hh:paraPr>`,
		id, al, margin, ls, margin, ls))
	h.paraIDs[key] = id
	return id
}

// xml: 더한 글자 모양 · 문단 모양을 넣은 header.xml
func (h *hwpxHeaderB) xml() []byte {
	s := string(hwpxHeader)
	if len(h.chars) > 0 {
		s = strings.Replace(s, "</hh:charProperties>", strings.Join(h.chars, "")+"</hh:charProperties>", 1)
		s = itemCntRe("charProperties").ReplaceAllString(s, fmt.Sprintf(`<hh:charProperties itemCnt="%d"`, h.charStart+len(h.chars)))
	}
	if len(h.paras) > 0 {
		s = strings.Replace(s, "</hh:paraProperties>", strings.Join(h.paras, "")+"</hh:paraProperties>", 1)
		s = itemCntRe("paraProperties").ReplaceAllString(s, fmt.Sprintf(`<hh:paraProperties itemCnt="%d"`, h.paraStart+len(h.paras)))
	}
	return []byte(s)
}

func hu(mm float64) int { return int(math.Round(mm * hwpPerMM)) }

func xmlEsc(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		default:
			if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

const hwpxNS = `xmlns:ha="http://www.hancom.co.kr/hwpml/2011/app" xmlns:hp="http://www.hancom.co.kr/hwpml/2011/paragraph" xmlns:hp10="http://www.hancom.co.kr/hwpml/2016/paragraph" xmlns:hs="http://www.hancom.co.kr/hwpml/2011/section" xmlns:hc="http://www.hancom.co.kr/hwpml/2011/core" xmlns:hh="http://www.hancom.co.kr/hwpml/2011/head" xmlns:hhs="http://www.hancom.co.kr/hwpml/2011/history" xmlns:hm="http://www.hancom.co.kr/hwpml/2011/master-page" xmlns:hpf="http://www.hancom.co.kr/schema/2011/hpf" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf/" xmlns:ooxmlchart="http://www.hancom.co.kr/hwpml/2016/ooxmlchart" xmlns:hwpunitchar="http://www.hancom.co.kr/hwpml/2016/HwpUnitChar" xmlns:epub="http://www.idpf.org/2007/ops" xmlns:config="urn:oasis:names:tc:opendocument:xmlns:config:1.0"`

const xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>`

func hwpxSection(tw, th, margin float64, pages [][]hwpxPic) string {
	// 한글은 가로 용지도 짧은 쪽을 width 로 적고 landscape="NARROWLY" 로 돌려요 (세로 = WIDELY)
	pw, ph, land := hu(tw), hu(th), "WIDELY"
	if tw > th {
		pw, ph, land = hu(th), hu(tw), "NARROWLY"
	}
	m := hu(margin)
	var s strings.Builder
	s.WriteString(xmlHead + `<hs:sec ` + hwpxNS + `>`)
	s.WriteString(`<hp:p id="0" paraPrIDRef="0" styleIDRef="0" pageBreak="0" columnBreak="0" merged="0"><hp:run charPrIDRef="0">`)
	s.WriteString(`<hp:secPr id="" textDirection="HORIZONTAL" spaceColumns="1134" tabStop="8000" tabStopVal="4000" tabStopUnit="HWPUNIT" outlineShapeIDRef="1" memoShapeIDRef="0" textVerticalWidthHead="0" masterPageCnt="0">`)
	s.WriteString(`<hp:grid lineGrid="0" charGrid="0" wonggojiFormat="0"/><hp:startNum pageStartsOn="BOTH" page="0" pic="0" tbl="0" equation="0"/>`)
	s.WriteString(`<hp:visibility hideFirstHeader="0" hideFirstFooter="0" hideFirstMasterPage="0" border="SHOW_ALL" fill="SHOW_ALL" hideFirstPageNum="0" hideFirstEmptyLine="0" showLineNumber="0"/>`)
	s.WriteString(`<hp:lineNumberShape restartType="0" countBy="0" distance="0" startNumber="0"/>`)
	fmt.Fprintf(&s, `<hp:pagePr landscape="%s" width="%d" height="%d" gutterType="LEFT_ONLY"><hp:margin header="0" footer="0" gutter="0" left="%d" right="%d" top="%d" bottom="%d"/></hp:pagePr>`, land, pw, ph, m, m, m, m)
	s.WriteString(`<hp:footNotePr><hp:autoNumFormat type="DIGIT" userChar="" prefixChar="" suffixChar=")" supscript="0"/><hp:noteLine length="-1" type="SOLID" width="0.12 mm" color="#000000"/><hp:noteSpacing betweenNotes="283" belowLine="567" aboveLine="850"/><hp:numbering type="CONTINUOUS" newNum="1"/><hp:placement place="EACH_COLUMN" beneathText="0"/></hp:footNotePr>`)
	s.WriteString(`<hp:endNotePr><hp:autoNumFormat type="DIGIT" userChar="" prefixChar="" suffixChar=")" supscript="0"/><hp:noteLine length="14692344" type="SOLID" width="0.12 mm" color="#000000"/><hp:noteSpacing betweenNotes="0" belowLine="567" aboveLine="850"/><hp:numbering type="CONTINUOUS" newNum="1"/><hp:placement place="END_OF_DOCUMENT" beneathText="0"/></hp:endNotePr>`)
	for _, t := range []string{"BOTH", "EVEN", "ODD"} {
		fmt.Fprintf(&s, `<hp:pageBorderFill type="%s" borderFillIDRef="1" textBorder="PAPER" headerInside="0" footerInside="0" fillArea="PAPER"><hp:offset left="1417" right="1417" top="1417" bottom="1417"/></hp:pageBorderFill>`, t)
	}
	s.WriteString(`</hp:secPr><hp:ctrl><hp:colPr id="" type="NEWSPAPER" layout="LEFT" colCount="1" sameSz="1" sameGap="0"/></hp:ctrl></hp:run><hp:run charPrIDRef="0"><hp:t/></hp:run></hp:p>`)
	id := 1000
	z := 0
	for pi, pics := range pages {
		pb := 0
		if pi > 0 {
			pb = 1
		}
		id++
		fmt.Fprintf(&s, `<hp:p id="%d" paraPrIDRef="0" styleIDRef="0" pageBreak="%d" columnBreak="0" merged="0">`, id, pb)
		for _, p := range pics {
			id++
			w, h := hu(p.w), hu(p.h)
			if w < 1 {
				w = 1
			}
			if h < 1 {
				h = 1
			}
			x, y := hu(p.x), hu(p.y)
			s.WriteString(`<hp:run charPrIDRef="0">`)
			if p.text != nil {
				id++
				writeHwpxTextBox(&s, p, id-1, id, z, w, h, x, y)
				s.WriteString(`</hp:run>`)
				z++
				continue
			}
			fmt.Fprintf(&s, `<hp:pic id="%d" zOrder="%d" numberingType="PICTURE" textWrap="IN_FRONT_OF_TEXT" textFlow="BOTH_SIDES" lock="0" dropcapstyle="None" href="" groupLevel="0" instid="%d" reverse="0">`, id, z, id)
			fmt.Fprintf(&s, `<hp:offset x="0" y="0"/><hp:orgSz width="%d" height="%d"/><hp:curSz width="%d" height="%d"/><hp:flip horizontal="0" vertical="0"/>`, w, h, w, h)
			fmt.Fprintf(&s, `<hp:rotationInfo angle="0" centerX="%d" centerY="%d" rotateimage="1"/>`, w/2, h/2)
			s.WriteString(`<hp:renderingInfo><hc:transMatrix e1="1" e2="0" e3="0" e4="0" e5="1" e6="0"/><hc:scaMatrix e1="1" e2="0" e3="0" e4="0" e5="1" e6="0"/><hc:rotMatrix e1="1" e2="0" e3="0" e4="0" e5="1" e6="0"/></hp:renderingInfo>`)
			fmt.Fprintf(&s, `<hp:imgRect><hc:pt0 x="0" y="0"/><hc:pt1 x="%d" y="0"/><hc:pt2 x="%d" y="%d"/><hc:pt3 x="0" y="%d"/></hp:imgRect>`, w, w, h, h)
			fmt.Fprintf(&s, `<hp:imgClip left="0" right="%d" top="0" bottom="%d"/><hp:inMargin left="0" right="0" top="0" bottom="0"/><hp:imgDim dimwidth="%d" dimheight="%d"/>`, w, h, w, h)
			fmt.Fprintf(&s, `<hc:img binaryItemIDRef="%s" bright="0" contrast="0" effect="REAL_PIC" alpha="0"/><hp:effects/>`, p.bin)
			fmt.Fprintf(&s, `<hp:sz width="%d" widthRelTo="ABSOLUTE" height="%d" heightRelTo="ABSOLUTE" protect="0"/>`, w, h)
			fmt.Fprintf(&s, `<hp:pos treatAsChar="0" affectLSpacing="0" flowWithText="0" allowOverlap="1" holdAnchorAndSO="0" vertRelTo="PAPER" horzRelTo="PAPER" vertAlign="TOP" horzAlign="LEFT" vertOffset="%d" horzOffset="%d"/>`, uint32(int32(y)), uint32(int32(x)))
			s.WriteString(`<hp:outMargin left="0" right="0" top="0" bottom="0"/><hp:shapeComment/></hp:pic></hp:run>`)
			z++
		}
		s.WriteString(`<hp:run charPrIDRef="0"><hp:t/></hp:run></hp:p>`)
	}
	s.WriteString(`</hs:sec>`)
	return s.String()
}

// writeHwpxTextBox: 테두리 없는 글상자(hp:rect + hp:drawText), 종이 기준 자리
func writeHwpxTextBox(s *strings.Builder, p hwpxPic, id, pid, z, w, h, x, y int) {
	t := p.text
	fmt.Fprintf(s, `<hp:rect id="%d" zOrder="%d" numberingType="NONE" textWrap="IN_FRONT_OF_TEXT" textFlow="BOTH_SIDES" lock="0" dropcapstyle="None" href="" groupLevel="0" instid="%d" ratio="0">`, id, z, id)
	fmt.Fprintf(s, `<hp:offset x="0" y="0"/><hp:orgSz width="%d" height="%d"/><hp:curSz width="%d" height="%d"/><hp:flip horizontal="0" vertical="0"/>`, w, h, w, h)
	fmt.Fprintf(s, `<hp:rotationInfo angle="0" centerX="%d" centerY="%d" rotateimage="1"/>`, w/2, h/2)
	s.WriteString(`<hp:renderingInfo><hc:transMatrix e1="1" e2="0" e3="0" e4="0" e5="1" e6="0"/><hc:scaMatrix e1="1" e2="0" e3="0" e4="0" e5="1" e6="0"/><hc:rotMatrix e1="1" e2="0" e3="0" e4="0" e5="1" e6="0"/></hp:renderingInfo>`)
	s.WriteString(`<hp:lineShape color="#000000" width="0" style="NONE" endCap="FLAT" headStyle="NORMAL" tailStyle="NORMAL" headfill="1" tailfill="1" headSz="SMALL_SMALL" tailSz="SMALL_SMALL" outlineStyle="NORMAL" alpha="0"/>`)
	if t.bg {
		s.WriteString(`<hc:fillBrush><hc:winBrush faceColor="#FFFFFF" hatchColor="#FFFFFF" alpha="0"/></hc:fillBrush>`)
	}
	s.WriteString(`<hp:shadow type="NONE" color="#B2B2B2" offsetX="0" offsetY="0" alpha="0"/>`)
	va := "TOP"
	if t.center {
		va = "CENTER"
	}
	fmt.Fprintf(s, `<hp:drawText lastWidth="%d" name="" editable="0"><hp:subList id="" textDirection="HORIZONTAL" lineWrap="BREAK" vertAlign="%s" linkListIDRef="0" linkListNextIDRef="0" textWidth="0" textHeight="0" hasTextRef="0" hasNumRef="0">`, w, va)
	fmt.Fprintf(s, `<hp:p id="%d" paraPrIDRef="%d" styleIDRef="0" pageBreak="0" columnBreak="0" merged="0"><hp:run charPrIDRef="%d"><hp:t>`, pid, t.paraPr, t.charPr)
	for i, l := range t.lines {
		if i > 0 {
			s.WriteString(`<hp:lineBreak/>`)
		}
		s.WriteString(xmlEsc(strings.ReplaceAll(l, "\t", " ")))
	}
	pad := hu(t.padX)
	fmt.Fprintf(s, `</hp:t></hp:run></hp:p></hp:subList><hp:textMargin left="%d" right="%d" top="0" bottom="0"/></hp:drawText>`, pad, pad)
	fmt.Fprintf(s, `<hc:pt0 x="0" y="0"/><hc:pt1 x="%d" y="0"/><hc:pt2 x="%d" y="%d"/><hc:pt3 x="0" y="%d"/>`, w, w, h, h)
	fmt.Fprintf(s, `<hp:sz width="%d" widthRelTo="ABSOLUTE" height="%d" heightRelTo="ABSOLUTE" protect="0"/>`, w, h)
	fmt.Fprintf(s, `<hp:pos treatAsChar="0" affectLSpacing="0" flowWithText="0" allowOverlap="1" holdAnchorAndSO="0" vertRelTo="PAPER" horzRelTo="PAPER" vertAlign="TOP" horzAlign="LEFT" vertOffset="%d" horzOffset="%d"/>`, uint32(int32(y)), uint32(int32(x)))
	s.WriteString(`<hp:outMargin left="0" right="0" top="0" bottom="0"/></hp:rect>`)
}

func writeHWPX(name string, tw, th, margin float64, pages [][]hwpxPic, bins []*hwpxBin, header []byte) ([]byte, int, error) {
	title := strings.TrimSuffix(strings.TrimSuffix(name, ".hwpx"), ".pdf")
	if strings.TrimSpace(title) == "" {
		title = "MSROAD 악보"
	}
	now := time.Now()
	var manifest, spine strings.Builder
	manifest.WriteString(`<opf:item id="header" href="Contents/header.xml" media-type="application/xml"/><opf:item id="section0" href="Contents/section0.xml" media-type="application/xml"/><opf:item id="settings" href="settings.xml" media-type="application/xml"/>`)
	for _, b := range bins {
		mt := "image/png"
		if b.ext == "jpg" {
			mt = "image/jpeg"
		}
		fmt.Fprintf(&manifest, `<opf:item id="%s" href="BinData/%s.%s" media-type="%s" isEmbeded="1"/>`, b.id, b.id, b.ext, mt)
	}
	spine.WriteString(`<opf:itemref idref="header" linear="yes"/><opf:itemref idref="section0" linear="yes"/>`)
	ts := now.UTC().Format("2006-01-02T15:04:05Z")
	content := xmlHead + `<opf:package ` + hwpxNS + ` version="" unique-identifier="" id="">` +
		`<opf:metadata><opf:title>` + xmlEsc(title) + `</opf:title><opf:language>ko</opf:language>` +
		`<opf:meta name="creator" content="text">MSROAD</opf:meta><opf:meta name="subject" content="text"/><opf:meta name="description" content="text"/>` +
		`<opf:meta name="lastsaveby" content="text">MSROAD</opf:meta><opf:meta name="CreatedDate" content="text">` + ts + `</opf:meta>` +
		`<opf:meta name="ModifiedDate" content="text">` + ts + `</opf:meta><opf:meta name="date" content="text">` + now.Format("2006-01-02 15:04") + `</opf:meta><opf:meta name="keyword" content="text"/></opf:metadata>` +
		`<opf:manifest>` + manifest.String() + `</opf:manifest><opf:spine>` + spine.String() + `</opf:spine></opf:package>`
	files := []struct {
		name string
		data []byte
	}{
		{"version.xml", []byte(xmlHead + `<hv:HCFVersion xmlns:hv="http://www.hancom.co.kr/hwpml/2011/version" tagetApplication="WORDPROCESSOR" major="5" minor="1" micro="1" buildNumber="0" os="1" xmlVersion="1.5" application="Hancom Office Hangul" appVersion="13, 0, 0, 1408 WIN32LEWindows_10"/>`)},
		{"Contents/header.xml", header},
		{"Contents/section0.xml", []byte(hwpxSection(tw, th, margin, pages))},
		{"Preview/PrvText.txt", []byte(title)},
		{"settings.xml", []byte(xmlHead + `<ha:HWPApplicationSetting xmlns:ha="http://www.hancom.co.kr/hwpml/2011/app" xmlns:config="urn:oasis:names:tc:opendocument:xmlns:config:1.0"><ha:CaretPosition listIDRef="0" paraIDRef="0" pos="0"/></ha:HWPApplicationSetting>`)},
		{"META-INF/container.rdf", []byte(xmlHead + `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about=""><ns0:hasPart xmlns:ns0="http://www.hancom.co.kr/hwpml/2016/meta/pkg#" rdf:resource="Contents/header.xml"/></rdf:Description><rdf:Description rdf:about="Contents/header.xml"><rdf:type rdf:resource="http://www.hancom.co.kr/hwpml/2016/meta/pkg#HeaderFile"/></rdf:Description><rdf:Description rdf:about=""><ns0:hasPart xmlns:ns0="http://www.hancom.co.kr/hwpml/2016/meta/pkg#" rdf:resource="Contents/section0.xml"/></rdf:Description><rdf:Description rdf:about="Contents/section0.xml"><rdf:type rdf:resource="http://www.hancom.co.kr/hwpml/2016/meta/pkg#SectionFile"/></rdf:Description><rdf:Description rdf:about=""><rdf:type rdf:resource="http://www.hancom.co.kr/hwpml/2016/meta/pkg#Document"/></rdf:Description></rdf:RDF>`)},
		{"Contents/content.hpf", []byte(content)},
		{"META-INF/container.xml", []byte(xmlHead + `<ocf:container xmlns:ocf="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:hpf="http://www.hancom.co.kr/schema/2011/hpf"><ocf:rootfiles><ocf:rootfile full-path="Contents/content.hpf" media-type="application/hwpml-package+xml"/><ocf:rootfile full-path="Preview/PrvText.txt" media-type="text/plain"/><ocf:rootfile full-path="META-INF/container.rdf" media-type="application/rdf+xml"/></ocf:rootfiles></ocf:container>`)},
		{"META-INF/manifest.xml", []byte(xmlHead + `<odf:manifest xmlns:odf="urn:oasis:names:tc:opendocument:xmlns:manifest:1.0"/>`)},
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// mimetype 은 맨 앞, 압축 없이 (한글이 이걸로 파일 종류를 알아봐요)
	mt := []byte("application/hwp+zip")
	hdr := &zip.FileHeader{Name: "mimetype", Method: zip.Store, CRC32: crc32.ChecksumIEEE(mt), CompressedSize64: uint64(len(mt)), UncompressedSize64: uint64(len(mt))}
	hdr.Modified = now
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		return nil, 0, err
	}
	w.Write(mt)
	put := func(name string, data []byte, method uint16) error {
		h := &zip.FileHeader{Name: name, Method: method}
		h.Modified = now
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	for _, f := range files {
		if err := put(f.name, f.data, zip.Deflate); err != nil {
			return nil, 0, err
		}
	}
	for _, b := range bins {
		method := zip.Deflate
		if b.ext == "jpg" {
			method = zip.Store // 이미 압축된 그림
		}
		if err := put("BinData/"+b.id+"."+b.ext, b.data, method); err != nil {
			return nil, 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), len(pages), nil
}
