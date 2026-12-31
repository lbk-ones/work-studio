package dbfile

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
)

// Workbook holds only directory entries and names. A preview can enumerate
// worksheets before touching potentially large XML parts.
type Workbook struct {
	ctx             context.Context
	parts           map[string]*zip.File
	sheets          []string
	targets         map[string]string
	styles, strings string
	epoch1904       bool
}

const (
	maxSheetRows  = 1048576
	maxSheetNames = 512
	maxCellChars  = 32767
	maxSheetBytes = 8 << 30
	maxZipParts   = 4096
	maxZipIndex   = 4 << 20
)

var errZipIndex = errors.New("Excel ZIP 目录读取超过 4 MiB 或包含过多部件")

// archive/zip materializes the full directory before File can be counted.
// Limit that pass independently of the worksheet and shared-string streams.
type workbookInput struct {
	io.ReaderAt
	ctx       context.Context
	indexLeft int
}

func (r *workbookInput) ReadAt(p []byte, offset int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.indexLeft >= 0 {
		if len(p) > r.indexLeft {
			return 0, errZipIndex
		}
		r.indexLeft -= len(p)
	}
	return r.ReaderAt.ReadAt(p, offset)
}

// ZIP64 can declare more than 65,535 entries. Check the total before
// archive/zip uses it as a capacity hint on a large file. The standard
// reader is still responsible for validating the archive itself.
func (r *workbookInput) checkZip64(size int64) error {
	const endSize, locatorSize, recordSize = 22, 20, 56
	// Each local header is at least 30 bytes. On smaller archives the
	// standard reader cannot preallocate beyond the ordinary ZIP limit.
	if size <= 65535*30 {
		return nil
	}
	// Include archive/zip's complete 65 KiB end-record search window.
	tail := make([]byte, (65<<10)+locatorSize)
	if _, err := r.ReadAt(tail, size-int64(len(tail))); err != nil {
		return err
	}
	end := bytes.LastIndex(tail[:len(tail)-endSize+4], []byte("PK\x05\x06"))
	if end < locatorSize || string(tail[end-locatorSize:end-locatorSize+4]) != "PK\x06\x07" {
		return nil
	}
	if binary.LittleEndian.Uint32(tail[end-locatorSize+4:]) != 0 || binary.LittleEndian.Uint32(tail[end-4:]) != 1 {
		return nil // not a single-volume ZIP64 locator
	}
	offset := binary.LittleEndian.Uint64(tail[end-locatorSize+8:])
	if offset > uint64(size-recordSize) {
		return errZipIndex
	}
	var record [recordSize]byte
	if _, err := r.ReadAt(record[:], int64(offset)); err != nil {
		return err
	}
	if string(record[:4]) == "PK\x06\x06" && binary.LittleEndian.Uint64(record[32:]) > maxZipParts {
		return errZipIndex
	}
	return nil
}

// OpenWorkbook reads only the selected local file. Relationship targets are
// keys in its ZIP directory. They never resolve to a network or filesystem URL.
func OpenWorkbook(ctx context.Context, src io.Reader) (*Workbook, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var r io.ReaderAt
	var size int64
	switch source := src.(type) {
	case *os.File:
		stat, err := source.Stat()
		if err != nil {
			return nil, err
		}
		r, size = source, stat.Size()
	case interface {
		io.ReaderAt
		Size() int64
	}:
		r, size = source, source.Size()
	case *bytes.Buffer:
		r, size = bytes.NewReader(source.Bytes()), int64(source.Len())
	default:
		return nil, errors.New("Excel 导入需要可按位置读取的本地文件")
	}
	input := &workbookInput{ReaderAt: r, ctx: ctx, indexLeft: maxZipIndex}
	if err := input.checkZip64(size); err != nil {
		return nil, err
	}
	z, err := zip.NewReader(input, size)
	input.indexLeft = -1
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, errZipIndex) {
			return nil, errZipIndex
		}
		return nil, errors.New("请选择未加密的 Excel .xlsx 工作簿")
	}
	if len(z.File) > maxZipParts {
		return nil, errors.New("Excel 工作簿包含过多部件")
	}
	b := &Workbook{ctx: ctx, parts: map[string]*zip.File{}, targets: map[string]string{}}
	for _, f := range z.File {
		if _, exists := b.parts[f.Name]; exists {
			return nil, errors.New("Excel 文件部件重复")
		}
		b.parts[f.Name] = f
	}
	type link struct {
		ID     string `xml:"Id,attr"`
		Kind   string `xml:"Type,attr"`
		Target string `xml:"Target,attr"`
		Mode   string `xml:"TargetMode,attr"`
	}
	var rels struct {
		XMLName xml.Name `xml:"Relationships"`
		Items   []link   `xml:"Relationship"`
	}
	if err = b.metadata("xl/_rels/workbook.xml.rels", &rels); err != nil {
		return nil, err
	}
	targets := map[string]string{}
	seen := make(map[string]bool, len(rels.Items))
	for _, rel := range rels.Items {
		if rel.ID == "" || seen[rel.ID] {
			return nil, errors.New("Excel 工作簿关系编号缺失或重复")
		}
		seen[rel.ID] = true
		if rel.Mode == "External" {
			continue
		}
		target := strings.TrimPrefix(rel.Target, "/")
		if !strings.HasPrefix(rel.Target, "/") {
			target = path.Join("xl", target)
		}
		switch path.Base(rel.Kind) {
		case "worksheet":
			targets[rel.ID] = target
		case "styles":
			b.styles = target
		case "sharedStrings":
			b.strings = target
		}
	}
	var wb struct {
		XMLName  xml.Name `xml:"workbook"`
		Settings struct {
			Date1904 bool `xml:"date1904,attr"`
		} `xml:"workbookPr"`
		Sheets []struct {
			Name  string `xml:"name,attr"`
			ID    string `xml:"id,attr"`
			State string `xml:"state,attr"`
		} `xml:"sheets>sheet"`
	}
	if err = b.metadata("xl/workbook.xml", &wb); err != nil {
		return nil, err
	}
	b.epoch1904 = wb.Settings.Date1904
	for _, sheet := range wb.Sheets {
		if sheet.State == "hidden" || sheet.State == "veryHidden" {
			continue
		}
		// Chart sheets have no tabular cells.
		target, ok := targets[sheet.ID]
		if !ok {
			continue
		}
		if sheet.Name == "" || len(sheet.Name) > 256 || b.targets[sheet.Name] != "" || len(b.sheets) >= maxSheetNames {
			return nil, errors.New("工作表名称无效、重复或工作表过多")
		}
		b.sheets = append(b.sheets, sheet.Name)
		b.targets[sheet.Name] = target
	}
	if len(b.sheets) == 0 {
		return nil, errors.New("Excel 文件没有可见的数据工作表")
	}
	return b, nil
}

func (b *Workbook) metadata(name string, dst any) error {
	part := b.parts[name]
	if part == nil || part.UncompressedSize64 > 4<<20 {
		return fmt.Errorf("Excel 部件 %s 缺失或超过 4 MiB", name)
	}
	rc, err := part.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	d := xml.NewDecoder(rc)
	if err = d.Decode(dst); err != nil {
		return fmt.Errorf("Excel 部件 %s 无效: %w", name, err)
	}
	// Read to EOF so an invalid CRC or malformed trailing XML is not
	// silently ignored after the closing tag of a metadata part.
	for {
		token, e := d.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			return fmt.Errorf("Excel 部件 %s 无效: %w", name, e)
		}
		switch v := token.(type) {
		case xml.Comment, xml.ProcInst:
			continue
		case xml.CharData:
			if len(bytes.TrimSpace(v)) == 0 {
				continue
			}
		}
		return fmt.Errorf("Excel 部件 %s 有额外内容", name)
	}
	return b.ctx.Err()
}

func (b *Workbook) Sheets() []string { return b.sheets }

// Token-level XML limits also apply to skipped elements and strings which
// span multiple rich-text runs. archive/zip checks the decompressed size and
// CRC as each selected part reaches EOF.
type sheetXML struct {
	ctx     context.Context
	rc      io.ReadCloser
	limit   *io.LimitedReader
	d       *xml.Decoder
	depth   int
	root    string
	started bool
}

func (b *Workbook) openXML(name string, maxBytes uint64, root string) (*sheetXML, error) {
	part := b.parts[name]
	if part == nil || part.UncompressedSize64 > maxBytes {
		return nil, fmt.Errorf("Excel 部件 %.128q 缺失或过大", name)
	}
	rc, err := part.Open()
	if err != nil {
		return nil, err
	}
	limit := &io.LimitedReader{R: rc}
	return &sheetXML{ctx: b.ctx, rc: rc, limit: limit, d: xml.NewDecoder(limit), root: root}, nil
}

func (x *sheetXML) token() (xml.Token, error) {
	if err := x.ctx.Err(); err != nil {
		return nil, err
	}
	x.limit.N = 1 << 20
	t, err := x.d.Token()
	if x.limit.N == 0 {
		return nil, errors.New("Excel XML 节点超过 1 MiB")
	}
	if err == io.EOF && !x.started {
		return nil, errors.New("Excel XML 缺少根元素")
	}
	switch item := t.(type) {
	case xml.StartElement:
		// Decoder.Token accepts sibling roots and non-whitespace text
		// outside the document. An XLSX part must have one known root.
		if x.depth == 0 {
			if x.started || item.Name.Local != x.root {
				return nil, errors.New("Excel XML 根元素无效或重复")
			}
			x.started = true
		}
		x.depth++
		if x.depth > 64 {
			return nil, errors.New("Excel XML 嵌套过深")
		}
	case xml.EndElement:
		x.depth--
	case xml.CharData:
		if x.depth == 0 {
			if !x.started {
				item = bytes.TrimPrefix(item, []byte("\xef\xbb\xbf"))
			}
			if len(bytes.TrimSpace(item)) != 0 {
				return nil, errors.New("Excel XML 根元素外有额外文本")
			}
		}
	case xml.Directive:
		return nil, errors.New("Excel 文件不支持 XML 指令")
	}
	return t, err
}

func attr(el xml.StartElement, k string) string {
	for _, a := range el.Attr {
		if a.Name.Local == k {
			return a.Value
		}
	}
	return ""
}

func (b *Workbook) Reader(opt Options) (*Reader, error) {
	name := opt.Sheet
	if name == "" {
		name = b.sheets[0]
	}
	target, ok := b.targets[name]
	if !ok {
		return nil, errors.New("找不到所选 Excel 工作表")
	}
	x, err := b.openXML(target, maxSheetBytes, "worksheet")
	if err != nil {
		return nil, err
	}
	s := &sheetRows{x: x, book: b}
	r := &Reader{ctx: b.ctx, xlsx: s}
	ok = false
	defer func() {
		if !ok {
			_ = r.Close()
		}
	}()
	row, err := s.next(0)
	if err == io.EOF {
		return nil, errors.New("Excel 工作表为空")
	}
	if err != nil {
		return nil, fmt.Errorf("Excel 首行无效: %w", err)
	}
	r.Columns = make([]string, len(row))
	for i, v := range row {
		if opt.Header {
			if v != nil {
				r.Columns[i] = *v
			}
		} else {
			r.Columns[i] = "列 " + strconv.Itoa(i+1)
		}
	}
	if !opt.Header {
		r.first = row
	}
	if _, err = r.validateColumns(); err != nil {
		return nil, err
	}
	ok = true
	return r, nil
}
