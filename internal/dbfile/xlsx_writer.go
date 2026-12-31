package dbfile

import (
	"archive/zip"
	"bufio"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Send XML directly to the ZIP entry. Inline strings remove the need for a
// workbook-sized string dictionary and prevent formula or number inference.
// ZIP metadata is emitted last, when the final sheet count is known.
type xlsxWriter struct {
	z            *zip.Writer
	out          *bufio.Writer
	columns      []string
	head         []*string
	sheets, rows int
	digits       [12]byte
	part         worksheetOutput
}

type worksheetOutput struct {
	w    io.Writer
	size uint64
}

func (part *worksheetOutput) Write(data []byte) (int, error) {
	n, err := part.w.Write(data)
	part.size += uint64(n)
	return n, err
}

const spreadsheetNS = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
const relNS = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
const pkgNS = "http://schemas.openxmlformats.org/package/2006/relationships"

func newXLSXWriter(dest io.Writer, names []string, header bool) (*xlsxWriter, error) {
	w := &xlsxWriter{z: zip.NewWriter(dest), columns: make([]string, len(names))}
	w.z.RegisterCompressor(zip.Deflate, func(dest io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(dest, flate.BestSpeed)
	})
	if header {
		w.head = make([]*string, len(names))
	}
	for i, name := range names {
		column := ""
		for n := i + 1; n > 0; n = (n - 1) / 26 {
			column = string(rune('A'+(n-1)%26)) + column
		}
		w.columns[i] = column
		if header {
			w.head[i] = &name
		}
	}
	if err := w.newSheet(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *xlsxWriter) newSheet() error {
	if w.sheets >= maxSheetNames {
		return errors.New("Excel 工作表过多，请使用 CSV 或 JSON")
	}
	w.sheets++
	w.rows = 0
	part, err := w.z.Create(fmt.Sprintf("xl/worksheets/sheet%d.xml", w.sheets))
	if err != nil {
		return err
	}
	w.part = worksheetOutput{w: part}
	if w.out == nil {
		w.out = bufio.NewWriterSize(&w.part, 64<<10)
	} else {
		w.out.Reset(&w.part)
	}
	w.out.WriteString(`<worksheet xmlns="` + spreadsheetNS + `">`)
	if w.head != nil {
		w.out.WriteString(`<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`)
	}
	w.out.WriteString(`<sheetFormatPr defaultColWidth="22" defaultRowHeight="16"/><sheetData>`)
	if w.head != nil {
		if err = w.write(w.head); err != nil {
			return fmt.Errorf("Excel 表头: %w", err)
		}
	}
	return nil
}

func (w *xlsxWriter) write(row []*string) error {
	// Some wide sheets reach the import XML limit well before the Excel
	// row limit. Reserve the worst case for one row (7-byte escapes, cell
	// tags and sheet footer) without double-encoding or buffering the row.
	const reserve = 7*maxRecord + maxColumns*128 + 1024
	if w.rows == maxSheetRows || w.part.size+uint64(w.out.Buffered())+reserve > maxSheetBytes {
		if err := w.endSheet(); err != nil {
			return err
		}
		if err := w.newSheet(); err != nil {
			return err
		}
	}
	w.rows++
	n := strconv.AppendInt(w.digits[:0], int64(w.rows), 10)
	out := w.out
	out.WriteString(`<row r="`)
	out.Write(n)
	out.WriteString(`">`)
	size := 0
	for i, v := range row {
		out.WriteString(`<c r="`)
		out.WriteString(w.columns[i])
		out.Write(n)
		out.WriteByte('"')
		if v == nil {
			out.WriteString("/>")
			continue
		}
		if err := checkExcelText(*v); err != nil {
			return fmt.Errorf("第 %d 列: %w", i+1, err)
		}
		if len(*v) > 253 && strings.Count(*v, "\n") > 253 {
			return fmt.Errorf("第 %d 列: Excel 单元格超过 253 个换行符，请改用 CSV 或 JSON", i+1)
		}
		size += len(*v)
		if size > maxRecord {
			return errors.New("单条 Excel 记录超过 3 MiB")
		}
		if w.rows == 1 && w.head != nil {
			out.WriteString(` s="1"`)
		}
		out.WriteString(` t="inlineStr"><is><t xml:space="preserve">`)
		writeExcelText(out, *v)
		out.WriteString("</t></is></c>")
	}
	_, err := out.WriteString("</row>")
	return err
}

// Write legal XML and SpreadsheetML text in one pass. Encode CR before XML
// newline normalization and escape a literal _xHHHH_ prefix only once.
func writeExcelText(out *bufio.Writer, v string) {
	begin := 0
	for i, r := range v {
		var replacement string
		switch r {
		case '&':
			replacement = "&amp;"
		case '<':
			replacement = "&lt;"
		case '>':
			replacement = "&gt;"
		case '_':
			if _, ok := xcode(v[i:]); ok {
				replacement = "_x005F_"
			}
		default:
			if r < 32 && r != '\n' && r != '\t' || r == '\uFFFE' || r == '\uFFFF' {
				replacement = fmt.Sprintf("_x%04X_", r)
			}
		}
		if replacement != "" {
			out.WriteString(v[begin:i])
			out.WriteString(replacement)
			begin = i + utf8.RuneLen(r)
		}
	}
	out.WriteString(v[begin:])
}

func (w *xlsxWriter) endSheet() error {
	w.out.WriteString("</sheetData>")
	if w.head != nil && w.rows > 1 {
		w.out.WriteString(`<autoFilter ref="A1:` + w.columns[len(w.columns)-1] + strconv.Itoa(w.rows) + `"/>`)
	}
	w.out.WriteString("</worksheet>")
	return w.out.Flush()
}

const excelStyles = `<styleSheet xmlns="` + spreadsheetNS + `">
<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><color rgb="FFFFFFFF"/><name val="Calibri"/></font></fonts>
<fills count="3"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill><fill><patternFill patternType="solid"><fgColor rgb="FF344C78"/><bgColor indexed="64"/></patternFill></fill></fills>
<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>
<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
<cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFill="1" applyFont="1"/></cellXfs>
<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles></styleSheet>`

func (w *xlsxWriter) finish() error {
	if err := w.endSheet(); err != nil {
		return err
	}
	var types, rels, book strings.Builder
	types.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
<Default Extension="xml" ContentType="application/xml"/>
<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	rels.WriteString(`<Relationships xmlns="` + pkgNS + `"><Relationship Id="style" Type="` + relNS + `/styles" Target="styles.xml"/>`)
	book.WriteString(`<workbook xmlns="` + spreadsheetNS + `" xmlns:r="` + relNS + `"><bookViews><workbookView/></bookViews><sheets>`)
	for i := 1; i <= w.sheets; i++ {
		fmt.Fprintf(&types, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="`+relNS+`/worksheet" Target="worksheets/sheet%d.xml"/>`, i, i)
		fmt.Fprintf(&book, `<sheet name="Data %d" sheetId="%d" r:id="rId%d"/>`, i, i, i)
	}
	types.WriteString("</Types>")
	rels.WriteString("</Relationships>")
	book.WriteString("</sheets></workbook>")
	for _, part := range []struct{ name, content string }{
		{"[Content_Types].xml", types.String()},
		{"_rels/.rels", `<Relationships xmlns="` + pkgNS + `"><Relationship Id="rId1" Type="` + relNS + `/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		{"xl/workbook.xml", book.String()},
		{"xl/_rels/workbook.xml.rels", rels.String()},
		{"xl/styles.xml", excelStyles},
	} {
		out, err := w.z.CreateHeader(&zip.FileHeader{Name: part.name, Method: zip.Store})
		if err != nil {
			return err
		}
		if _, err = io.WriteString(out, part.content); err != nil {
			return err
		}
	}
	return w.z.Close()
}
