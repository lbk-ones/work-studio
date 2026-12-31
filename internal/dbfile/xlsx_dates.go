package dbfile

import (
	"encoding/xml"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

type excelFormat uint8

const (
	dateFormat excelFormat = 1
	timeFormat excelFormat = 2
)

// Basic built-in date/time formats and explicit custom date patterns.
// Preserve all other numeric spellings verbatim, including big integers.
func excelDateKind(id int, code string) excelFormat {
	switch id {
	case 14, 15, 16, 17, 27, 28, 29, 30, 31, 34, 35, 36, 50, 51, 52, 53, 54, 55, 56, 57, 58:
		return dateFormat
	case 18, 19, 20, 21, 32, 33, 45, 47:
		return timeFormat
	case 22:
		return dateFormat | timeFormat
	case 46: // [h]:mm:ss measures elapsed time, not a date.
		return 0
	}
	var kind excelFormat
	quoted, bracket, escape := false, false, false
	code = strings.ToLower(code)
	for i, r := range code {
		switch {
		case escape:
			escape = false
		case r == '"':
			quoted = !quoted
		case quoted:
			continue
		case r == '\\' || r == '_' || r == '*':
			escape = true
		case r == '[':
			// Elapsed hours, minutes or seconds have no calendar epoch.
			// Preserve the underlying decimal day count, even beyond 24h.
			if text, _, ok := strings.Cut(code[i+1:min(i+4, len(code))], "]"); ok {
				switch text {
				case "h", "hh", "m", "mm", "s", "ss":
					return 0
				}
			}
			bracket = true
		case r == ']':
			bracket = false
		case bracket:
			continue
		case r == 'y' || r == 'd':
			kind |= dateFormat
		case r == 'h' || r == 's':
			kind |= timeFormat
		}
	}
	return kind
}

func (s *sheetRows) loadStyles() error {
	x, err := s.book.openXML(s.book.styles, 16<<20, "styleSheet")
	if err != nil {
		return err
	}
	defer x.rc.Close()
	custom := map[int]excelFormat{}
	inStyles := false
	for {
		t, err := x.token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch el := t.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "numFmt":
				if len(custom) >= 65536 {
					return errors.New("Excel 数字格式过多")
				}
				if id, e := strconv.Atoi(attr(el, "numFmtId")); e == nil {
					custom[id] = excelDateKind(id, attr(el, "formatCode"))
				}
			case "cellXfs":
				inStyles = true
			case "xf":
				if !inStyles {
					continue
				}
				if len(s.styles) >= 65536 {
					return errors.New("Excel 样式过多")
				}
				id, _ := strconv.Atoi(attr(el, "numFmtId"))
				kind, ok := custom[id]
				if !ok {
					kind = excelDateKind(id, "")
				}
				s.styles = append(s.styles, kind)
			}
		case xml.EndElement:
			if el.Name.Local == "cellXfs" {
				inStyles = false
			}
		}
	}
}

func (s *sheetRows) formatNumber(style, raw string) (string, error) {
	if s.styles == nil {
		if err := s.loadStyles(); err != nil {
			return "", err
		}
	}
	i, err := strconv.Atoi(style)
	if err != nil || i < 0 || i >= len(s.styles) {
		return "", errors.New("Excel 样式编号无效")
	}
	kind := s.styles[i]
	if kind == 0 {
		return raw, nil
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(n) || n < 0 || n >= 2958466 {
		return "", errors.New("Excel 日期超出范围")
	}
	days := int(n)
	millis := int64(math.Round((n - float64(days)) * 86400000))
	// Preserve a hidden date or time part rather than silently dropping it.
	if millis != 0 {
		kind |= timeFormat
	}
	if days != 0 {
		kind |= dateFormat
	}
	base := time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
	if s.book.epoch1904 {
		base = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	} else if days == 60 {
		return "", errors.New("Excel 日期 1900-02-29 不存在")
	} else if days > 60 {
		days--
	}
	value := base.AddDate(0, 0, days).Add(time.Duration(millis) * time.Millisecond)
	if value.Year() > 9999 {
		return "", errors.New("Excel 日期超出范围")
	}
	switch kind {
	case dateFormat:
		return value.Format("2006-01-02"), nil
	case timeFormat:
		return value.Format("15:04:05.999"), nil
	}
	return value.Format("2006-01-02 15:04:05.999"), nil
}
