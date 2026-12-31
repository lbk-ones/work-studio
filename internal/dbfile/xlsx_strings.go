package dbfile

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Decode each SpreadsheetML _xHHHH_ escape once. For example the encoded
// spelling _x005F_x000D_ represents the literal text "_x000D_".
func xcode(v string) (rune, bool) {
	if len(v) < 7 || v[0] != '_' || v[1] != 'x' || v[6] != '_' {
		return 0, false
	}
	n, err := strconv.ParseUint(v[2:6], 16, 16)
	return rune(n), err == nil
}

func unescapeXLSX(v string) (string, error) {
	if strings.Contains(v, "_x") {
		var out strings.Builder
		for len(v) > 0 {
			r, ok := xcode(v)
			if !ok {
				out.WriteByte(v[0])
				v = v[1:]
				continue
			}
			v = v[7:]
			if utf16.IsSurrogate(r) {
				other, ok := xcode(v)
				r = utf16.DecodeRune(r, other)
				if !ok || r == '\uFFFD' {
					return "", errors.New("Excel 文本含无效 UTF-16 转义")
				}
				v = v[7:]
			}
			out.WriteRune(r)
		}
		v = out.String()
	}
	return v, checkExcelText(v)
}

func checkExcelText(v string) error {
	if len(v) <= maxCellChars {
		return nil
	}
	n := 0
	for _, r := range v {
		n += utf16.RuneLen(r)
		if n > maxCellChars {
			return errors.New("Excel 单元格超过 32,767 个字符，请改用 CSV 或 JSON")
		}
	}
	return nil
}

// Shared strings can be much larger than a preview. Index on demand,
// keeping a small recent window and spilling earlier bytes to a private file.
// Limit offsets to 4M entries (16 MiB) regardless of XML count attributes.
type sharedCells struct {
	stream  *sheetXML
	tmp     *os.File
	offsets []uint32
	base    uint32
	data    []byte
}

func (s *sharedCells) close() error {
	var err error
	if s.stream != nil {
		err = s.stream.rc.Close()
		s.stream = nil
	}
	if s.tmp != nil {
		err = errors.Join(err, s.tmp.Close(), os.Remove(s.tmp.Name()))
		s.tmp = nil
	}
	s.offsets = nil
	s.data = nil
	return err
}

func (s *sharedCells) lookup(b *Workbook, index int) (string, error) {
	if index >= 4<<20 {
		return "", errors.New("Excel 共享字符串超过 4194304 项")
	}
	if s.stream == nil {
		var err error
		s.stream, err = b.openXML(b.strings, 512<<20, "sst")
		if err != nil {
			return "", err
		}
		s.offsets = []uint32{0}
	}
	for len(s.offsets) <= index+1 {
		t, err := s.stream.token()
		if err == io.EOF {
			return "", errors.New("Excel 共享字符串编号越界")
		}
		if err != nil {
			return "", err
		}
		el, ok := t.(xml.StartElement)
		if !ok || el.Name.Local != "si" {
			continue
		}
		v, _, err := s.stream.cellText()
		if err != nil {
			return "", err
		}
		v, err = unescapeXLSX(v)
		if err != nil {
			return "", err
		}
		if len(s.data)+len(v) > 4<<20 {
			if s.tmp == nil {
				s.tmp, err = os.CreateTemp("", ".workstudio-xlsx-*")
				if err != nil {
					return "", err
				}
			}
			if _, err = s.tmp.Write(s.data); err != nil {
				return "", err
			}
			s.base += uint32(len(s.data))
			s.data = s.data[:0]
		}
		s.data = append(s.data, v...)
		s.offsets = append(s.offsets, s.base+uint32(len(s.data)))
	}
	start, end := s.offsets[index], s.offsets[index+1]
	if start >= s.base {
		return string(s.data[start-s.base : end-s.base]), nil
	}
	data := make([]byte, end-start)
	_, err := s.tmp.ReadAt(data, int64(start))
	return string(data), err
}

func (s *sharedCells) verify() error {
	if s.stream == nil {
		return nil
	}
	for {
		_, err := s.stream.token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
