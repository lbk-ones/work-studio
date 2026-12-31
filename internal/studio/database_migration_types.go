package studio

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

type migrationField struct {
	from, to             p.DBColumn
	fromKind, toKind     string
	fromEngine, toEngine string
	parameter            string
}

func migrationTypeName(name string) string {
	typ := strings.TrimSpace(strings.ToUpper(name))
	if start := strings.IndexByte(typ, '('); start >= 0 {
		if end := strings.IndexByte(typ, ')'); end > start {
			typ = strings.TrimSpace(typ[:start] + " " + strings.TrimSpace(typ[end+1:]))
		}
	}
	return typ
}

func migrationKind(engine string, col p.DBColumn) string {
	typ := migrationTypeName(col.Type)
	if engine == "sqlite" {
		// Dynamic NUMERIC and REAL affinity may have rounded values before
		// JDBC sees them. Verify the storage class of every selected value.
		switch typ {
		case "INTEGER", "TINYINT", "SMALLINT", "MEDIUMINT", "INT", "BIGINT", "INT2", "INT8":
			return "integer"
		case "TEXT", "CHAR", "VARCHAR", "CHARACTER", "CHARACTER VARYING", "CLOB", "NVARCHAR":
			return "text"
		case "BLOB":
			return "bytes"
		}
		return ""
	}
	switch typ {
	case "DATE":
		return "date"
	case "TIME", "TIME WITHOUT TIME ZONE":
		return "time"
	case "TIMESTAMP WITH TIME ZONE", "TIMESTAMPTZ":
		return "zoned"
	case "JSON", "JSONB":
		return "json"
	case "BIT":
		if engine == "mysql" && col.Size <= 1 {
			return "bool"
		}
		return ""
	}
	kind := rowFieldKind(engine, typ)
	switch kind {
	case "epoch":
		return "zoned"
	case "temporal":
		return "timestamp"
	default:
		return kind
	}
}

func planMigrationField(left, right string, from, to p.DBColumn) (migrationField, error) {
	f := migrationField{from: from, to: to, fromEngine: left, toEngine: right, fromKind: migrationKind(left, from), toKind: migrationKind(right, to), parameter: "?"}
	if f.fromKind == "" || f.toKind == "" {
		return f, errors.New("类型无法无损传输，请跳过该列")
	}
	if to.Generated {
		return f, errors.New("不能写入目标生成列")
	}
	if f.toKind == "decimal" && (to.Size < 0 || to.Size == 0 && right != "postgresql" || to.Size > 0 && (to.Scale == nil || *to.Scale < 0 || *to.Scale > to.Size)) {
		return f, errors.New("无法核实目标小数精度")
	}
	if f.toKind == "zoned" && right == "mysql" {
		f.parameter = "FROM_UNIXTIME(?)"
	}
	if f.toKind == "json" && (left != right || !strings.EqualFold(from.Type, to.Type)) {
		return f, errors.New("不同 JSON 类型可能转换数值，请改用文本目标列")
	}
	if f.fromKind == f.toKind || f.toKind == "text" && f.fromKind != "bytes" {
		return f, nil
	}
	switch f.fromKind + ">" + f.toKind {
	case "integer>decimal", "decimal>integer", "bool>integer", "integer>bool", "text>uuid":
		return f, nil
	}
	return f, errors.New("无法安全转换，请调整字段映射")
}

func (f migrationField) bindType() string {
	switch f.toKind {
	case "bytes":
		return "BINARY"
	case "decimal":
		return "DECIMAL"
	case "integer":
		if f.toEngine == "sqlite" {
			return "BIGINT"
		}
	case "bool":
		return "BOOLEAN"
	case "text":
		return "VARCHAR"
	case "zoned":
		if f.toEngine == "mysql" {
			return "DECIMAL"
		}
	case "timestamp", "time", "date":
		// Keep a timezone-free wall time out of Connector/J's timezone conversion.
		if f.toEngine == "mysql" {
			return "VARCHAR"
		}
	}
	return f.to.Type
}

func (f migrationField) integer(value string) (string, error) {
	whole, fraction, _ := strings.Cut(value, ".")
	if strings.Trim(fraction, "0") != "" {
		return "", errors.New("小数部分无法写入整数")
	}
	typ := migrationTypeName(f.to.Type)
	bits := 64
	if f.toEngine != "sqlite" {
		switch strings.TrimSuffix(typ, " UNSIGNED") {
		case "TINYINT":
			bits = 8
		case "SMALLINT", "INT2", "SMALLSERIAL":
			bits = 16
		case "MEDIUMINT":
			bits = 24
		case "INT", "INT4", "INTEGER", "SERIAL":
			bits = 32
		}
	}
	if strings.HasSuffix(typ, " UNSIGNED") {
		if _, err := strconv.ParseUint(whole, 10, bits); err != nil {
			return "", errors.New("超出目标无符号整数范围")
		}
	} else if _, err := strconv.ParseInt(whole, 10, bits); err != nil {
		return "", errors.New("超出目标整数范围")
	}
	if f.toEngine == "mysql" && f.to.AutoIncrement && compareRowNumbers(whole, "0") == 0 {
		return "", errors.New("零值可能触发目标自动编号")
	}
	return whole, nil
}

func (f migrationField) decimal(value string) error {
	if strings.HasSuffix(migrationTypeName(f.to.Type), " UNSIGNED") && compareRowNumbers(value, "0") < 0 {
		return errors.New("无符号小数不能为负")
	}
	if f.to.Size == 0 && f.toEngine == "postgresql" {
		return nil
	}
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(value, "-"), ".")
	scale := *f.to.Scale
	if len(strings.TrimLeft(whole, "0")) > f.to.Size-scale || len(strings.TrimRight(fraction, "0")) > scale {
		return fmt.Errorf("超过目标小数精度 (%d, %d)", f.to.Size, scale)
	}
	return nil
}

func (f migrationField) checkText(value string) error {
	if f.toEngine == "postgresql" && strings.ContainsRune(value, 0) {
		return errors.New("PostgreSQL 文本不支持 NUL")
	}
	if !utf8.ValidString(value) {
		return errors.New("文本不是有效 UTF-8")
	}
	if f.to.Size > 0 && utf8.RuneCountInString(value) > f.to.Size {
		return fmt.Errorf("超过目标长度 %d", f.to.Size)
	}
	switch migrationTypeName(f.to.Type) {
	case "CHAR", "BPCHAR", "CHARACTER":
		if strings.HasSuffix(value, " ") {
			return errors.New("定长字符会丢失尾部空格")
		}
	case "TINYTEXT":
		if len(value) > 255 {
			return errors.New("超过 TINYTEXT 字节限制")
		}
	}
	return nil
}

func migrationInstant(engine, value string) (time.Time, error) {
	if engine == "mysql" {
		whole, fraction, _ := strings.Cut(value, ".")
		seconds, err := strconv.ParseInt(whole, 10, 64)
		if err != nil || seconds < 1 || len(fraction) > 6 || !validRowNumber(value, false) {
			return time.Time{}, errors.New("无效时间戳")
		}
		nanos, _ := strconv.ParseInt(fraction+strings.Repeat("0", 9-len(fraction)), 10, 64)
		return time.Unix(seconds, nanos).UTC(), nil
	}
	if engine == "postgresql" {
		value += "Z"
	}
	value = strings.Replace(value, " ", "T", 1)
	if n := len(value); n > 10 && (value[n-3] == '+' || value[n-3] == '-') {
		value += ":00"
	}
	return time.Parse(time.RFC3339Nano, value)
}

// The only numeric conversions use decimal text or width-checked integers.
// Never send untrusted data back as SQL literals or expose it in a local error.
func (f migrationField) convert(cell *string) (*string, error) {
	if cell == nil {
		if !f.to.Nullable || f.to.AutoIncrement || f.to.PrimaryKey {
			return nil, errors.New("目标不允许空值或会自动生成编号")
		}
		return nil, nil
	}
	value := *cell
	var instant time.Time
	switch f.fromKind {
	case "integer", "decimal":
		if !validRowNumber(value, f.fromKind == "integer") {
			return nil, errors.New("无法精确表示数值")
		}
	case "bool":
		switch strings.ToLower(value) {
		case "1", "t", "true":
			value = "1"
		case "0", "f", "false":
			value = "0"
		default:
			return nil, errors.New("无效的布尔值")
		}
	case "zoned":
		var err error
		instant, err = migrationInstant(f.fromEngine, value)
		if err != nil {
			return nil, errors.New("无法精确转换带时区时间")
		}
		value = instant.UTC().Format(time.RFC3339Nano)
	}
	var err error
	switch f.toKind {
	case "integer":
		value, err = f.integer(value)
	case "decimal":
		err = f.decimal(value)
	case "bool":
		if value != "0" && value != "1" {
			err = errors.New("布尔列仅接受 0 或 1")
		}
	case "text":
		err = f.checkText(value)
	case "uuid":
		if !rowUUID.MatchString(value) {
			err = errors.New("无效 UUID")
		}
	case "json":
		if !json.Valid([]byte(value)) {
			err = errors.New("无效 JSON")
		}
	case "bytes":
		if len(value)%2 != 0 || strings.IndexFunc(value, func(c rune) bool {
			return !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F')
		}) >= 0 {
			err = errors.New("无效二进制字段")
		}
		if f.to.Size > 0 && (len(value)/2 > f.to.Size || migrationTypeName(f.to.Type) == "BINARY" && len(value)/2 != f.to.Size) {
			err = errors.New("二进制长度与目标不符")
		}
		value = "0x" + value
	case "date", "timestamp", "time":
		layout := time.DateTime
		if f.toKind == "date" {
			layout = time.DateOnly
		}
		if f.toKind == "time" {
			layout = time.TimeOnly
		}
		if _, bad := time.Parse(layout, value); bad != nil {
			err = errors.New("日期或时间无法精确转换")
		}
	case "zoned":
		if f.toEngine == "mysql" {
			seconds := instant.Unix()
			if seconds < 1 || seconds > 2147483647 || instant.Nanosecond()%1000 != 0 {
				return nil, errors.New("超过 MySQL TIMESTAMP 范围或精度")
			}
			value = fmt.Sprintf("%d.%06d", seconds, instant.Nanosecond()/1000)
		}
	}
	if err != nil {
		return nil, err
	}
	if f.toKind == "timestamp" || f.toKind == "time" || f.toKind == "zoned" {
		if err = validateDatabaseImportScale(f.to, value); err != nil {
			return nil, err
		}
		if f.to.Scale == nil {
			if _, part, ok := strings.Cut(value, "."); ok && strings.Trim(part, "0Z") != "" {
				return nil, errors.New("无法核实目标时间小数位数")
			}
		}
	}
	if value == *cell {
		return cell, nil
	}
	out := value
	return &out, nil
}
