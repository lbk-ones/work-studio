package dbfile

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type sheetRows struct {
	book                   *Workbook
	x                      *sheetXML
	shared                 sharedCells
	styles                 []excelFormat
	row                    int
	inData, seenData, done bool
}

func (s *sheetRows) close() error {
	if s.done {
		return nil
	}
	s.done = true
	return errors.Join(s.x.rc.Close(), s.shared.close())
}

// Missing cells are SQL NULL. Explicit inline/shared strings preserve even
// the empty string. Gaps in row numbers do not synthesize rows of NULLs.
func (s *sheetRows) next(width int) ([]*string, error) {
	if s.done {
		return nil, io.EOF
	}
	for {
		token, err := s.x.token()
		if err == io.EOF {
			if !s.seenData || s.inData {
				return nil, errors.New("Excel 工作表数据不完整")
			}
			if err = s.shared.verify(); err != nil {
				return nil, err
			}
			if err = s.close(); err != nil {
				return nil, err
			}
			return nil, io.EOF
		}
		if err != nil {
			return nil, err
		}
		switch el := token.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "sheetData":
				if s.seenData || s.x.depth != 2 {
					return nil, errors.New("Excel 工作表数据区层级无效或重复")
				}
				s.inData, s.seenData = true, true
			case "row":
				if !s.inData {
					continue
				}
				if s.x.depth != 3 {
					return nil, errors.New("Excel 数据行层级无效")
				}
				n := s.row + 1
				if ref := attr(el, "r"); ref != "" {
					n, err = strconv.Atoi(ref)
				}
				if err != nil || n <= s.row || n > maxSheetRows {
					return nil, errors.New("Excel 行号无效或顺序错误")
				}
				s.row = n
				row, err := s.readRow(width)
				if err != nil {
					return nil, fmt.Errorf("工作表第 %d 行: %w", n, err)
				}
				if len(row) > 0 {
					return row, nil
				}
			}
		case xml.EndElement:
			if el.Name.Local == "sheetData" {
				s.inData = false
			}
		}
	}
}

func cellIndex(ref string, row int) (int, error) {
	n, i := 0, 0
	for i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z' {
		n = n*26 + int(ref[i]-'A') + 1
		if n > maxColumns {
			return 0, errors.New("Excel 列数超过 4096")
		}
		i++
	}
	r, err := strconv.Atoi(ref[i:])
	if err != nil || n == 0 || r != row {
		return 0, fmt.Errorf("Excel 单元格地址 %.32q 无效", ref)
	}
	return n - 1, nil
}

func (s *sheetRows) readRow(width int) ([]*string, error) {
	var out []*string
	prev, size := -1, 0
	empty := true
	for {
		t, err := s.x.token()
		if err != nil {
			return nil, err
		}
		switch el := t.(type) {
		case xml.StartElement:
			if el.Name.Local == "row" || el.Name.Local == "c" && s.x.depth != 4 {
				return nil, errors.New("Excel 数据行或单元格层级无效")
			}
			if el.Name.Local != "c" {
				continue
			}
			i := prev + 1
			if ref := attr(el, "r"); ref != "" {
				i, err = cellIndex(ref, s.row)
				if err != nil {
					return nil, err
				}
			}
			if i <= prev || i >= maxColumns {
				return nil, errors.New("Excel 单元格乱序、重复或超过 4096 列")
			}
			prev = i
			v, err := s.readCell(el)
			if err != nil {
				return nil, fmt.Errorf("第 %d 列: %w", i+1, err)
			}
			if v != nil {
				size += len(*v)
				if size > maxRecord {
					return nil, errors.New("单条 Excel 记录超过 3 MiB")
				}
			}
			if width > 0 && i >= width {
				if v != nil {
					return nil, errors.New("数据列超出首行范围，请补全表头")
				}
				continue
			}
			// Ignore rows containing only formatting, which can extend to
			// the end of a sheet. Explicit unstyled blank cells are retained.
			if v == nil && attr(el, "s") != "" {
				// A styled but blank data cell needs no storage. Allocating
				// a full-width result for each formatted tail row can cause
				// gigabytes of garbage on a wide worksheet.
				if width > 0 {
					continue
				}
			} else {
				empty = false
			}
			if out == nil {
				out = make([]*string, width)
			}
			if i >= len(out) {
				out = append(out, make([]*string, i+1-len(out))...)
			}
			out[i] = v
		case xml.EndElement:
			if el.Name.Local == "row" {
				if empty {
					return nil, nil
				}
				return out, nil
			}
		}
	}
}

func (s *sheetRows) readCell(el xml.StartElement) (*string, error) {
	kind := attr(el, "t")
	if kind == "e" {
		return nil, errors.New("Excel 单元格包含错误，请修正后重试")
	}
	raw, exists, err := s.x.cellText()
	if err != nil {
		return nil, err
	}
	if !exists || raw == "" && kind != "str" && kind != "inlineStr" {
		return nil, nil
	}
	switch kind {
	case "inlineStr", "str", "d":
		raw, err = unescapeXLSX(raw)
	case "s":
		n, e := strconv.Atoi(raw)
		if e != nil || n < 0 {
			return nil, errors.New("Excel 共享字符串编号无效")
		}
		raw, err = s.shared.lookup(s.book, n)
	case "b":
		val, e := strconv.ParseBool(raw)
		if e != nil {
			return nil, errors.New("Excel 布尔值无效")
		}
		raw = strconv.FormatBool(val)
	case "", "n":
		if style := attr(el, "s"); style != "" && (style != "0" || s.book.styles != "") {
			raw, err = s.formatNumber(style, raw)
		}
	default:
		return nil, fmt.Errorf("未知 Excel 类型 %.32q", kind)
	}
	if err != nil {
		return nil, err
	}
	return &raw, nil
}

// Read a cell or shared string, flattening rich-text runs without including
// phonetic guides. Cached formula values may be stale, so never import them.
func (x *sheetXML) cellText() (string, bool, error) {
	level := x.depth
	text, phonetic := false, false
	exists, scalar := false, false
	var value strings.Builder
	for x.depth >= level {
		t, err := x.token()
		if err != nil {
			return "", false, err
		}
		switch el := t.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "f":
				return "", false, errors.New("包含公式，请在 Excel 中复制并粘贴为值后重试")
			case "c", "row", "si":
				return "", false, errors.New("Excel 单元格内容嵌套无效")
			case "rPh":
				phonetic = true
			case "v", "t":
				if !phonetic {
					if scalar || text || el.Name.Local == "v" && exists {
						return "", false, errors.New("Excel 单元格有重复或混合的值")
					}
					scalar = el.Name.Local == "v"
					exists, text = true, true
				}
			}
		case xml.EndElement:
			if el.Name.Local == "rPh" {
				phonetic = false
			}
			if el.Name.Local == "t" || el.Name.Local == "v" {
				text = false
			}
		case xml.CharData:
			if text {
				if value.Len()+len(el) > maxCellChars*7 {
					return "", false, errors.New("Excel 单元格内容过长")
				}
				value.Write(el)
			}
		}
	}
	return value.String(), exists, nil
}
