package dbfile

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fixtureWorkbook(t *testing.T, sheet, shared, styles string, epoch bool) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, value := range map[string]string{
		"xl/workbook.xml": fmt.Sprintf(`<workbook xmlns:r="r"><workbookPr date1904="%t"/><sheets>
			<sheet name="汇总" r:id="sheet1" state="hidden"/>
			<sheet name="明细" r:id="sheet2"/></sheets></workbook>`, epoch),
		"xl/_rels/workbook.xml.rels": `<Relationships>
			<Relationship Id="sheet1" Type="r/worksheet" Target="worksheets/sheet1.xml"/>
			<Relationship Id="sheet2" Type="r/worksheet" Target="/xl/worksheets/custom.xml"/>
			<Relationship Id="style" Type="r/styles" Target="styles.xml"/>
			<Relationship Id="sst" Type="r/sharedStrings" Target="sharedStrings.xml"/>
		</Relationships>`,
		"xl/styles.xml":            styles,
		"xl/worksheets/custom.xml": sheet,
		"xl/sharedStrings.xml":     shared,
	} {
		part, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(part, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

func TestXLSXTextAndSheetRollover(t *testing.T) {
	var buf bytes.Buffer
	names := []string{"=name", "<escaped &>", "备注"}
	opt := Options{Format: "xlsx", Header: true, Protect: true}
	w, err := NewWriter(&buf, names, opt)
	if err != nil {
		t.Fatal(err)
	}
	rows := [][]*string{
		{new("=HYPERLINK(\"https://example.org\")"), new("+12345678901234567890"), new("-123.4300")},
		{new("  @foo\t"), new("a\r\nb\rc\t_中文_🛠️<&>_x0010_\x00"), new(" ")},
		{nil, nil, new("")},
		{nil, nil, nil},
	}
	for _, row := range rows {
		if err = w.Write(row); err != nil {
			t.Fatal(err)
		}
	}
	w.xlsx.rows = maxSheetRows
	if err = w.Write(rows[0]); err != nil {
		t.Fatal(err)
	}
	// Simulate a wide worksheet just below the XML limit without writing
	// 8 GiB in a unit test. The next data row starts another sheet.
	w.xlsx.part.size = maxSheetBytes - 1024
	if err = w.Write(rows[0]); err != nil {
		t.Fatal(err)
	}
	if err = w.Finish(); err != nil {
		t.Fatal(err)
	}
	if w.Protected != 0 {
		t.Error("XLSX should not insert CSV apostrophes")
	}
	book, err := OpenWorkbook(t.Context(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(book.Sheets(), []string{"Data 1", "Data 2", "Data 3"}) {
		t.Fatal(book.Sheets())
	}
	for i, sheet := range book.Sheets() {
		opt.Sheet = sheet
		r, err := book.Reader(opt)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(r.Columns, names) {
			t.Fatalf("bad header %q", r.Columns)
		}
		if i == 1 {
			rows = rows[:1]
		}
		for j, want := range rows {
			got, err := r.Read()
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("row %d %d: %v %v", i, j, got, err)
			}
		}
		if _, err = r.Read(); err != io.EOF {
			t.Fatal("extra row", err)
		}
		if err = r.Close(); err != nil {
			t.Fatal(err)
		}
	}
	rc, err := book.parts["xl/worksheets/sheet1.xml"].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	xml, err := io.ReadAll(rc)
	if err != nil || bytes.Contains(xml, []byte("<f>")) || !bytes.Contains(xml, []byte(`t="inlineStr"`)) {
		t.Fatal("unexpected formula", err)
	}
}

func TestXLSXZipDirectoryBudget(t *testing.T) {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	comment := strings.Repeat("x", 65535)
	for i := range 66 {
		if _, err := z.CreateHeader(&zip.FileHeader{Name: strconv.Itoa(i), Comment: comment}); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWorkbook(t.Context(), &buf); !errors.Is(err, errZipIndex) {
		t.Fatal("oversized index", err)
	}
	data := make([]byte, 2<<20)
	record := data[len(data)-98:]
	copy(record, "PK\x06\x06")
	binary.LittleEndian.PutUint64(record[32:], maxZipParts+1)
	copy(record[56:], "PK\x06\x07")
	binary.LittleEndian.PutUint64(record[64:], uint64(len(data)-98))
	binary.LittleEndian.PutUint32(record[72:], 1)
	copy(record[76:], "PK\x05\x06")
	binary.LittleEndian.PutUint16(record[86:], 0xffff)
	if _, err := OpenWorkbook(t.Context(), bytes.NewReader(data)); !errors.Is(err, errZipIndex) {
		t.Fatal("ZIP64 entry count not bounded", err)
	}
}

func TestXLSXSharedTextAndTypes(t *testing.T) {
	const sheet = `<worksheet><sheetData>
	<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="inlineStr"><is><t>B</t></is></c><c r="D1" t="str"><v>D</v></c></row>
	<row r="2"><c r="A2" t="s"><v>1</v></c><c r="C2" t="b"><v>1</v></c><c r="D2"><v>123456789012345678901.0000100</v></c></row>
	<row r="3"><c r="D3" s="1"/></row>
	<row r="7"><c r="A7" s="1"><v>61</v></c><c r="B7" s="2"><v>0.5</v></c><c r="C7" s="3"><v>61.5</v></c><c r="D7" s="4"><v>00.3400</v></c></row>
	</sheetData></worksheet>`
	const sst = `<sst uniqueCount="9999999999"><si><t>日期</t></si><si><r><t>部</t></r><r><t>门_x000D_</t></r><rPh><t>skip</t></rPh></si></sst>`
	const styles = `<styleSheet><numFmts><numFmt numFmtId="170" formatCode="yyyy-mm-dd hh:mm:ss"/><numFmt numFmtId="171" formatCode="0.000 &quot;days&quot;"/></numFmts>
	<cellXfs><xf/><xf numFmtId="14"/><xf numFmtId="20"/><xf numFmtId="170"/><xf numFmtId="171"/></cellXfs></styleSheet>`
	for _, epoch := range []bool{false, true} {
		src := fixtureWorkbook(t, sheet, sst, styles, epoch)
		book, err := OpenWorkbook(t.Context(), src)
		if err != nil || !reflect.DeepEqual(book.Sheets(), []string{"明细"}) {
			t.Fatal("visible sheets", err)
		}
		r, err := book.Reader(Options{Format: "xlsx", Header: true})
		if err != nil || !reflect.DeepEqual(r.Columns, []string{"日期", "B", "", "D"}) {
			t.Fatal("shared header", err)
		}
		date := "1900-03-01"
		if epoch {
			date = "1904-03-02"
		}
		for _, want := range [][]*string{
			{new("部门\r"), nil, new("true"), new("123456789012345678901.0000100")},
			{&date, new("12:00:00"), new(date + " 12:00:00"), new("00.3400")},
		} {
			got, err := r.Read()
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("data mismatch", err)
			}
		}
		if _, err = r.Read(); err != io.EOF {
			t.Fatal("extra row", err)
		}
	}
}

func TestXLSXRejectsInvalidInput(t *testing.T) {
	const first = `<worksheet><sheetData><row><c t="str"><v>field</v></c></row>`
	for name, fragment := range map[string]string{
		"formula":              `<c><f>1+2</f><v>3</v></c>`,
		"cell error":           `<c t="e"><v>#VALUE!</v></c>`,
		"empty error":          `<c t="e"/>`,
		"repeated value":       `<c><v>1</v><v>2</v></c>`,
		"mixed values":         `<c><v>1</v><is><t>2</t></is></c>`,
		"nested cells":         `<c><c><v>2</v></c></c>`,
		"bad shared id":        `<c t="s"><v>3</v></c>`,
		"bad date":             `<c s="1"><v>60</v></c>`,
		"extra column":         `<c r="B2"><v>1</v></c>`,
		"too wide":             `<c r="XFD2"><v>1</v></c>`,
		"wrong row":            `<c r="A3"><v>1</v></c>`,
		"duplicate coordinate": `<c r="A2"/><c r="A2"/>`,
		"malformed XML":        `<c><v>0</c>`,
		"unbounded text":       `<c t="inlineStr"><is><t>` + strings.Repeat("X", 1<<20) + `</t></is></c>`,
		"overlong UTF16":       `<c t="inlineStr"><is><t>` + strings.Repeat("🪴", 16384) + `</t></is></c>`,
		"bad surrogate":        `<c t="str"><v>_xD824_</v></c>`,
	} {
		t.Run(name, func(t *testing.T) {
			src := fixtureWorkbook(t, first+"<row>"+fragment+"</row></sheetData></worksheet>", "<sst/>", `<styleSheet><cellXfs><xf/><xf numFmtId="14"/></cellXfs></styleSheet>`, false)
			r, err := NewReader(src, Options{Format: "xlsx", Header: true})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if _, err = r.Read(); err == nil || err == io.EOF || !strings.Contains(err.Error(), "第 2 行") {
				t.Fatal("invalid cell not rejected with row", err)
			}
		})
	}
	r, err := NewReader(fixtureWorkbook(t, first+"<row><c><v>2</v></c></row>", "", "", false), Options{Format: "xlsx", Header: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err = r.Read(); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Read(); err == nil || err == io.EOF {
		t.Fatal("malformed tail treated as end of input")
	}
	if _, err = NewReader(strings.NewReader("junk"), Options{Format: "xlsx"}); err == nil {
		t.Fatal("accepted bad XLSX")
	}
}

func TestXLSXValidatesPartRootsAndTail(t *testing.T) {
	const data = `<sheetData><row><c><v>1</v></c></row></sheetData>`
	const sheet = "<worksheet>" + data + "</worksheet>"
	for _, tc := range []struct{ name, sheet, shared string }{
		{"wrong root", "<wrong>" + data + "</wrong>", ""},
		{"duplicate root", sheet + "<worksheet/>", ""},
		{"trailing text", sheet + "tail", ""},
		{"nested data", "<worksheet><other>" + data + "</other></worksheet>", ""},
		{"shared strings tail", `<worksheet><sheetData><row><c t="s"><v>0</v></c></row></sheetData></worksheet>`, `<sst><si><t>ok</t></si></sst><sst/>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewReader(fixtureWorkbook(t, tc.sheet, tc.shared, "", false), Options{Format: "xlsx"})
			if err != nil {
				return
			}
			defer r.Close()
			for err == nil {
				_, err = r.Read()
			}
			if err == io.EOF {
				t.Fatal("malformed XML accepted as a complete worksheet")
			}
		})
	}
}

func TestXLSXElapsedFormatsKeepRawNumber(t *testing.T) {
	const styles = `<styleSheet><numFmts>
	<numFmt numFmtId="165" formatCode="[h]:mm:ss"/><numFmt numFmtId="166" formatCode="[mm]:ss.000"/>
	<numFmt numFmtId="167" formatCode="[$-409]yyyy-mm-dd hh:mm:ss"/></numFmts>
	<cellXfs><xf numFmtId="14"/><xf numFmtId="46"/><xf numFmtId="165"/><xf numFmtId="166"/><xf numFmtId="167"/></cellXfs></styleSheet>`
	const sheet = `<worksheet><sheetData><row>
	<c s="0"><v>61</v></c><c s="1"><v>1.50</v></c><c s="2"><v>1.50</v></c>
	<c s="3"><v>1.23456789012</v></c><c s="4"><v>61.5</v></c>
	</row></sheetData></worksheet>`
	r, err := NewReader(fixtureWorkbook(t, sheet, "", styles, false), Options{Format: "xlsx"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	row, err := r.Read()
	if err != nil || !reflect.DeepEqual(row, []*string{new("1900-03-01"), new("1.50"), new("1.50"), new("1.23456789012"), new("1900-03-01 12:00:00")}) {
		for i, v := range row {
			if v != nil {
				t.Log(i, *v)
			}
		}
		t.Fatal("calendar dates and elapsed durations must stay distinct", err)
	}
}

func TestXLSXSharedTextSpillAndCancellation(t *testing.T) {
	const sheet = `<worksheet><sheetData>
	<row><c t="s"><v>139</v></c></row><row><c t="s"><v>0</v></c></row>
	</sheetData></worksheet>`
	const count = 140
	var sst strings.Builder
	sst.WriteString("<sst>")
	large := strings.Repeat("x", 31000)
	for i := 0; i < count; i++ {
		fmt.Fprintf(&sst, "<si><t>%d%s</t></si>", i, large)
	}
	sst.WriteString("</sst>")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	src := fixtureWorkbook(t, sheet, sst.String(), "", false)
	r, err := NewReaderContext(ctx, src, Options{Format: "xlsx"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.xlsx.shared.tmp == nil {
		t.Fatal("shared dictionary did not spill")
	}
	path := r.xlsx.shared.tmp.Name()
	for _, n := range []string{"139", "0"} {
		got, err := r.Read()
		if err != nil || *got[0] != n+large {
			t.Fatal("spill ordering", err)
		}
	}
	cancel()
	if _, err = r.Read(); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation", err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("shared strings leaked", err)
	}
}

func TestXLSXLimitsAndWrites(t *testing.T) {
	w, err := NewWriter(io.Discard, []string{"c"}, Options{Format: "xlsx"})
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Write([]*string{new(strings.Repeat("水", 32767))}); err != nil {
		t.Fatal(err)
	}
	if err = w.Write([]*string{new(strings.Repeat("x", 32768))}); err == nil || !strings.Contains(err.Error(), "32,767") {
		t.Fatal("silent truncation", err)
	}
	w, err = NewWriter(io.Discard, []string{"c"}, Options{Format: "xlsx"})
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Write([]*string{new(strings.Repeat("\n", 254))}); err == nil || !strings.Contains(err.Error(), "253") {
		t.Fatal("unrepresentable newline count", err)
	}
}

// This optional check crosses a real Excel worksheet boundary and verifies
// every row. Sampling Go heap is diagnostic, not a platform-specific limit.
func TestXLSXMillionRows(t *testing.T) {
	if os.Getenv("WORK_STUDIO_DATABASE_XLSX_STRESS") != "1" {
		t.Skip("set WORK_STUDIO_DATABASE_XLSX_STRESS=1 to stream a million rows")
	}
	const count = 1048600
	f, err := os.Create(filepath.Join(t.TempDir(), "split.xlsx"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	opts := Options{Format: "xlsx", Header: true}
	names := []string{"id", "precision", "text"}
	w, err := NewWriter(f, names, opts)
	if err != nil {
		t.Fatal(err)
	}
	var peak uint64
	sample := func() {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		peak = max(peak, stats.HeapAlloc)
	}
	start := time.Now()
	row := []*string{nil, new("100123456789012345.0000000000001"), new("中文 <内容> =1+2")}
	for i := 1; i <= count; i++ {
		row[0] = new(strconv.Itoa(i))
		if err = w.Write(row); err != nil {
			t.Fatal(err)
		}
		if i%5000 == 0 {
			sample()
		}
	}
	if err = w.Finish(); err != nil {
		t.Fatal(err)
	}
	if err = f.Sync(); err != nil {
		t.Fatal(err)
	}
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d rows (%d bytes) in %s, sampled peak heap %.2f MiB", count, fi.Size(), time.Since(start).Round(time.Millisecond), float64(peak)/(1<<20))
	peak = 0
	start = time.Now()
	b, err := OpenWorkbook(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Sheets()) != 2 {
		t.Fatal(b.Sheets())
	}
	actual := 0
	for i, name := range b.Sheets() {
		opts.Sheet = name
		r, err := b.Reader(opts)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if !reflect.DeepEqual(r.Columns, names) {
			t.Fatal("missing sheet header", name)
		}
		for {
			v, err := r.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			actual++
			if *v[0] != strconv.Itoa(actual) || *v[1] != *row[1] || *v[2] != *row[2] {
				t.Fatal("bad row", actual)
			}
			if actual%5000 == 0 {
				sample()
			}
		}
		if i == 0 && actual != maxSheetRows-1 {
			t.Fatal("split point", actual)
		}
	}
	if actual != count {
		t.Fatal("row count", actual)
	}
	t.Logf("read %d rows in %s, sampled peak heap %.2f MiB", actual, time.Since(start).Round(time.Millisecond), float64(peak)/(1<<20))
}

func BenchmarkXLSXExport(b *testing.B) {
	row := []*string{new("932409850693578302"), new("中文客户名"), new("891.5600000000001001"), nil, new("=1+2")}
	for b.Loop() {
		w, err := NewWriter(io.Discard, []string{"id", "客户", "金额", "空", "文本"}, Options{Format: "xlsx", Header: true})
		if err != nil {
			b.Fatal(err)
		}
		for range 10000 {
			if err = w.Write(row); err != nil {
				b.Fatal(err)
			}
		}
		if err = w.Finish(); err != nil {
			b.Fatal(err)
		}
	}
}
