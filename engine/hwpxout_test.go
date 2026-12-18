package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func readZip(t *testing.T, b []byte) (*zip.Reader, map[string][]byte) {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		d, _ := io.ReadAll(rc)
		rc.Close()
		m[f.Name] = d
	}
	return zr, m
}

func wellFormed(t *testing.T, name string, b []byte) {
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		_, err := d.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("%s: XML 오류 %v", name, err)
		}
	}
}

func pngBytes(t *testing.T, im image.Image) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBuildHWPX(t *testing.T) {
	// A3 가로 편집 화면, 2쪽: 1쪽 = 원본 그대로 JPEG + 왼쪽 반만 보이는 PNG(자르기) + 구분선, 2쪽 = 회전(EXIF 6) JPEG
	jpg := jpegWithOrientation(t, halves(400, 200), 1)
	rot := jpegWithOrientation(t, halves(400, 200), 6) // 돌리면 200×400, 위 = 빨강 · 아래 = 파랑
	pngData := base64.StdEncoding.EncodeToString(pngBytes(t, halves(300, 100)))
	lib := map[string][]byte{"a#0": jpg, "b#0": rot}
	resolve := func(id string, p int) ([]byte, error) { return lib[id+"#"+strconv.Itoa(p)], nil }
	spec := &PrintSpec{Name: "주일 예배 <1>", W: 420, H: 297, Pages: []PrintPage{
		{Ops: []PrintOp{
			{Type: "image", ID: "a", P: 0, Box: []float64{20, 20, 180, 90}},
			{Type: "image", Data: pngData, Box: []float64{220, 20, 180, 60}, Clip: []float64{220, 20, 90, 60}},
			{Type: "line", Line: []float64{210, 20, 210, 277}, Width: 0.25, Gray: 0.62},
			{Type: "image", ID: "a", P: 0, Box: []float64{20, 150, 180, 90}}, // 같은 그림 = 한 번만 넣어요
		}},
		{Ops: []PrintOp{{Type: "image", ID: "b", P: 0, Box: []float64{100, 30, 100, 200}}}},
	}}
	for _, paper := range []string{"A3", "A4"} {
		doc, pages, err := buildHWPX(spec, paper, resolve)
		if err != nil {
			t.Fatal(err)
		}
		if pages != 2 {
			t.Fatalf("pages %d", pages)
		}
		zr, files := readZip(t, doc)
		if zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store || string(files["mimetype"]) != "application/hwp+zip" {
			t.Fatal("mimetype 은 맨 앞 · 압축 없이")
		}
		for name, b := range files {
			if strings.HasSuffix(name, ".xml") || strings.HasSuffix(name, ".hpf") || strings.HasSuffix(name, ".rdf") {
				wellFormed(t, name, b)
			}
		}
		sec := string(files["Contents/section0.xml"])
		if n := strings.Count(sec, "<hp:pic "); n != 5 {
			t.Fatalf("그림 %d개 (5개여야)", n)
		}
		if strings.Count(sec, `pageBreak="1"`) != 1 {
			t.Fatal("쪽 나누기 1번")
		}
		bins := 0
		for name := range files {
			if strings.HasPrefix(name, "BinData/") {
				bins++
			}
		}
		if bins != 4 { // jpg · 자른 png · 회색 막대 · 돌린 jpg
			t.Fatalf("그림 파일 %d개 (4개여야)", bins)
		}
		if !strings.Contains(sec, `landscape="NARROWLY"`) {
			t.Fatal("가로 용지")
		}
		// 용지 크기 (짧은 쪽 = width)
		want := map[string][2]int{"A3": {hu(297), hu(420)}, "A4": {hu(210), hu(297)}}[paper]
		if !strings.Contains(sec, `width="`+strconv.Itoa(want[0])+`" height="`+strconv.Itoa(want[1])+`" gutterType`) {
			t.Fatalf("%s 용지 크기가 달라요", paper)
		}
		// 여백: 가장 가까운 악보(칸이 있는 그림)까지 = 위 20mm(A3) → 네 방향 20mm, A4 는 71% → 14mm
		mm := map[string]float64{"A3": 20, "A4": 14}[paper]
		if !strings.Contains(sec, `left="`+strconv.Itoa(hu(mm))+`" right="`+strconv.Itoa(hu(mm))+`"`) {
			m := regexp.MustCompile(`<hp:margin[^>]*>`).FindString(sec)
			t.Fatalf("%s 여백 %vmm 여야: %s", paper, mm, m)
		}
		// 첫 그림 자리 (A4 는 비율 그대로 줄여요)
		_, _, k, ox, oy := hwpxFit(420, 297, paper)
		if !strings.Contains(sec, `vertOffset="`+strconv.Itoa(hu(20*k+oy))+`" horzOffset="`+strconv.Itoa(hu(20*k+ox))+`"`) {
			t.Fatalf("%s 첫 그림 위치", paper)
		}
		if !strings.Contains(string(files["Contents/content.hpf"]), "<opf:title>주일 예배 &lt;1&gt;</opf:title>") {
			t.Fatal("제목")
		}
		// 자른 그림: 300×100 중 왼쪽 반 = 150×100, 모두 빨강
		for name, b := range files {
			if !strings.HasPrefix(name, "BinData/") || !strings.HasSuffix(name, ".png") {
				continue
			}
			im, _ := png.Decode(bytes.NewReader(b))
			if im.Bounds().Dx() == 150 && im.Bounds().Dy() == 100 {
				r, _, bl, _ := im.At(140, 50).RGBA()
				if r>>8 < 180 || bl>>8 > 60 {
					t.Fatal("자른 그림이 빨강이 아니에요")
				}
			}
		}
		// 돌린 그림: 200×400, 위 빨강 · 아래 파랑
		found := false
		for name, b := range files {
			if !strings.HasPrefix(name, "BinData/") || !strings.HasSuffix(name, ".jpg") {
				continue
			}
			im, _, err := image.Decode(bytes.NewReader(b))
			if err != nil || im.Bounds().Dx() != 200 {
				continue
			}
			top := color.RGBAModel.Convert(im.At(100, 50)).(color.RGBA)
			bot := color.RGBAModel.Convert(im.At(100, 350)).(color.RGBA)
			if im.Bounds().Dy() != 400 || top.R < 150 || bot.B < 150 {
				t.Fatalf("돌린 그림 %v top=%v bot=%v", im.Bounds(), top, bot)
			}
			found = true
		}
		if !found {
			t.Fatal("돌린 그림이 없어요")
		}
		if out := os.Getenv("HWPX_OUT"); out != "" {
			os.WriteFile(out+"-"+paper+".hwpx", doc, 0o644)
		}
	}
}

func TestHWPXOriginalKept(t *testing.T) {
	// 자르기 · 회전이 없으면 원본 그대로 (화질 그대로)
	jpg := jpegWithOrientation(t, halves(64, 32), 1)
	b, ext, err := hwpxImage(jpg, hwpxRect{0, 0, 10, 5}, hwpxRect{0, 0, 10, 5})
	if err != nil || ext != "jpg" || !bytes.Equal(b, jpg) {
		t.Fatal("원본 그대로여야 해요")
	}
}

func TestHWPXPortraitToA3(t *testing.T) {
	// A4 세로 편집 화면 → A3 로 내보내면 141% 로 키우고 세로(WIDELY) 그대로
	jpg := jpegWithOrientation(t, halves(64, 32), 1)
	spec := &PrintSpec{Name: "세로", W: 210, H: 297, Pages: []PrintPage{{Ops: []PrintOp{
		{Type: "image", ID: "a", Box: []float64{15, 15, 180, 90}, Clip: []float64{15, 15, 180, 90}},
	}}}}
	doc, _, err := buildHWPX(spec, "A3", func(string, int) ([]byte, error) { return jpg, nil })
	if err != nil {
		t.Fatal(err)
	}
	_, files := readZip(t, doc)
	sec := string(files["Contents/section0.xml"])
	if !strings.Contains(sec, `landscape="WIDELY" width="`+strconv.Itoa(hu(297))+`" height="`+strconv.Itoa(hu(420))+`"`) {
		t.Fatal("A3 세로여야 해요")
	}
	_, _, k, _, _ := hwpxFit(210, 297, "A3")
	if math.Abs(k-math.Sqrt2) > 0.01 {
		t.Fatalf("k=%v", k)
	}
	if !strings.Contains(sec, `<hp:sz width="`+strconv.Itoa(hu(180*k))+`"`) {
		t.Fatal("크기를 141%로 키워야 해요")
	}
}

func TestHWPXText(t *testing.T) {
	// 글자 = 한글 글상자(진짜 글자). 그림 파일은 만들지 않아요.
	png1 := base64.StdEncoding.EncodeToString(pngBytes(t, halves(40, 10)))
	spec := &PrintSpec{Name: "글자", W: 420, H: 297, Pages: []PrintPage{{Ops: []PrintOp{
		{Type: "image", Data: png1, Box: []float64{20, 5, 180, 6}, Text: &PrintText{Lines: []string{"주일 & <예배>"}, Size: 4.2, Wt: 700, Align: "center", Color: "#1b1a2b"}},
		{Type: "image", Data: png1, Box: []float64{150, 130, 120, 20}, Text: &PrintText{Lines: []string{"전주 후 2절부터", "후렴 2번"}, Size: 5.6, Wt: 700, Align: "center", Color: "#e5484d", Bg: true, Pad: 1.2, Lh: 7.3}},
		{Type: "image", Data: png1, Box: []float64{30, 260, 90, 8}, Text: &PrintText{Lines: []string{"광고"}, Size: 4.2, Wt: 500, Align: "left", Color: "javascript:"}},
	}}}}
	doc, _, err := buildHWPX(spec, "A3", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, files := readZip(t, doc)
	for name := range files {
		if strings.HasPrefix(name, "BinData/") {
			t.Fatalf("글자는 그림이 아니어야 해요: %s", name)
		}
	}
	wellFormed(t, "header", files["Contents/header.xml"])
	sec, head := string(files["Contents/section0.xml"]), string(files["Contents/header.xml"])
	if strings.Count(sec, "<hp:rect ") != 3 || strings.Count(sec, "<hp:pic ") != 0 {
		t.Fatal("글상자 3개")
	}
	if !strings.Contains(sec, "<hp:t>주일 &amp; &lt;예배&gt;</hp:t>") || !strings.Contains(sec, "<hp:t>전주 후 2절부터<hp:lineBreak/>후렴 2번</hp:t>") {
		t.Fatal("글자 내용")
	}
	if strings.Count(sec, "<hc:fillBrush>") != 1 {
		t.Fatal("흰 바탕은 하나만")
	}
	// 글자 모양: 4.2mm = 11.9pt 굵게, 5.6mm 빨강 굵게, 보통 (이상한 색은 기본색)
	for _, want := range []string{`height="1191" textColor="#1B1A2B"`, `textColor="#E5484D"`, `<hh:charProperties itemCnt="10"`, `<hh:paraProperties itemCnt="23"`,
		`horizontal="CENTER" vertical="BASELINE"/><hh:heading type="NONE" idRef="0" level="0"/><hh:breakSetting breakLatinWord="KEEP_WORD" breakNonLatinWord="KEEP_WORD" widowOrphan="0" keepWithNext="0" keepLines="0" pageBreakBefore="0" lineWrap="SQUEEZE"/>`,
		`<hh:lineSpacing type="PERCENT" value="130" unit="HWPUNIT"/>`} {
		if !strings.Contains(head, want) {
			t.Fatalf("머리 정보에 %s 가 없어요", want)
		}
	}
	if strings.Count(head, "<hh:bold/>") < 2 {
		t.Fatal("굵게")
	}
}
