package studio

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

type comparePlan struct {
	engine     string
	names      [2]string
	fields     []compareField
	keys       []int
	params     []*string
	paramTypes []string
	where      string
	limit      int
	noSQL      string
}

type compareField struct {
	p.DBColumn
	quoted, kind string
	key          bool
}

func compareIdentifier(s string) bool {
	return len(s) <= 1024 && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (t DatabaseRowTable) object() p.DBObject {
	return p.DBObject{Catalog: t.Catalog, Schema: t.Schema, Name: t.Table, Type: "TABLE"}
}

func planRowComparison(engine string, req DatabaseRowComparison, meta [2]p.DBResponse) (*comparePlan, error) {
	plan := &comparePlan{engine: engine, limit: req.Limit}
	var quote func(string) string
	for i, table := range []DatabaseRowTable{req.Source, req.Target} {
		if engine == "mysql" && table.Catalog == "" || engine != "mysql" && table.Schema == "" {
			return nil, errors.New("请选择明确的数据库或模式")
		}
		plan.names[i], quote = databaseTargetName(engine, "", table.object())
	}
	source, target := meta[0].Columns, meta[1].Columns
	if len(source) == 0 || len(source) != len(target) {
		return nil, errors.New("两张表的字段数量不一致或缺少字段，请先对比表结构")
	}
	byName := make(map[string]p.DBColumn, len(target))
	for _, f := range target {
		byName[f.Name] = f
	}
	index := make(map[string]int, len(source))
	var pk []string
	for i, a := range source {
		b, ok := byName[a.Name]
		if !ok || a.Name == "" || !compareIdentifier(a.Name) {
			return nil, fmt.Errorf("字段 %q 缺失、重复或名称无效，请先对比表结构", a.Name)
		}
		delete(byName, a.Name)
		if !strings.EqualFold(a.Type, b.Type) || a.JDBCType != b.JDBCType || a.Size != b.Size || !reflect.DeepEqual(a.Scale, b.Scale) {
			return nil, fmt.Errorf("字段 %q 的类型、长度或精度不一致，请先对比表结构", a.Name)
		}
		kind := rowFieldKind(engine, b.Type)
		if kind == "" {
			return nil, fmt.Errorf("字段 %q 的类型 %s 尚不支持可靠对比", b.Name, b.Type)
		}
		if a.PrimaryKey {
			pk = append(pk, a.Name)
		}
		index[a.Name] = i
		plan.fields = append(plan.fields, compareField{DBColumn: b, quoted: quote(a.Name), kind: kind})
		if b.Generated && plan.noSQL == "" {
			plan.noSQL = fmt.Sprintf("目标字段 %q 为生成列或只读标识列，仅提供差异", b.Name)
		}
	}
	keys := req.Keys
	if len(keys) == 0 {
		keys = pk
	}
	if len(keys) == 0 || len(keys) > 32 {
		return nil, errors.New("请选择 1 至 32 个字段组成唯一键")
	}
	for _, name := range keys {
		pos, ok := index[name]
		if !ok || plan.fields[pos].key {
			return nil, fmt.Errorf("键字段 %q 不存在或重复", name)
		}
		f := &plan.fields[pos]
		switch f.kind {
		case "integer", "decimal", "text", "uuid":
		default:
			return nil, fmt.Errorf("键字段 %q 只支持整数、精确小数、文本或 UUID", name)
		}
		f.key = true
		plan.keys = append(plan.keys, pos)
	}
	if !plan.coversPrimary() && !plan.coversUnique(meta[1].Indexes) {
		plan.noSQL = "所选键未覆盖目标表的主键或唯一索引，仅提供差异"
	}
	if len(req.Filters) > 12 {
		return nil, errors.New("最多设置 12 个筛选条件")
	}
	var clauses []string
	for _, filter := range req.Filters {
		pos, ok := index[filter.Column]
		if !ok || !plan.fields[pos].key {
			return nil, errors.New("请仅使用所选键字段筛选双方的比较范围")
		}
		f := plan.fields[pos]
		if !slices.Contains([]string{"=", "<>", ">", ">=", "<", "<="}, filter.Operator) {
			return nil, errors.New("无效的筛选运算符")
		}
		value := filter.Value
		if len(value) > 4096 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return nil, errors.New("单个筛选值限 4096 字节且不能包含 NUL")
		}
		expr, param, typ := f.quoted, "?", "VARCHAR"
		switch f.kind {
		case "integer", "decimal":
			if !validRowNumber(value, f.kind == "integer") || len(value) > 128 {
				return nil, fmt.Errorf("字段 %q 需要十进制数值筛选条件", f.Name)
			}
			if engine == "mysql" {
				whole, fraction, _ := strings.Cut(strings.TrimPrefix(value, "-"), ".")
				if len(whole)+len(fraction) > 65 || len(fraction) > 30 {
					return nil, fmt.Errorf("字段 %q 的筛选值超过 MySQL 精确小数范围", f.Name)
				}
			}
			typ = "DECIMAL"
		case "uuid":
			if !rowUUID.MatchString(value) {
				return nil, fmt.Errorf("字段 %q 需要完整 UUID 筛选条件", f.Name)
			}
			typ = "UUID"
		case "text":
			if postgresPaddedChar(engine, f.Type) {
				value = strings.TrimRight(value, " ")
			}
			expr, param = plan.bytes(expr), plan.bytes(param)
		}
		clauses = append(clauses, expr+" "+filter.Operator+" "+param)
		plan.paramTypes = append(plan.paramTypes, typ)
		plan.params = append(plan.params, &value)
	}
	if len(clauses) > 0 {
		plan.where = " WHERE " + strings.Join(clauses, " AND ")
	}
	return plan, nil
}

func (p *comparePlan) coversPrimary() bool {
	hasPrimary := false
	for _, field := range p.fields {
		if field.PrimaryKey {
			if !field.key {
				return false
			}
			hasPrimary = true
		}
	}
	return hasPrimary
}

func (p *comparePlan) coversUnique(indexes []p.DBIndex) bool {
	names := make([]string, 0, len(p.keys))
	for _, key := range p.keys {
		names = append(names, p.fields[key].Name)
	}
	for _, idx := range indexes {
		if idx.Unique && len(idx.Columns) > 0 && !slices.ContainsFunc(idx.Columns, func(name string) bool { return !slices.Contains(names, name) }) {
			return true
		}
	}
	return false
}

// Restrict the inputs to types with a stable, lossless JDBC representation.
// The JDBC code alone is ambiguous, e.g. BIT / TINYINT(1) and JSON / VARCHAR.
func rowFieldKind(engine, name string) string {
	typ := strings.TrimSuffix(strings.ToUpper(name), " UNSIGNED")
	switch typ {
	case "TINYINT", "SMALLINT", "MEDIUMINT", "INT", "INTEGER", "BIGINT", "INT2", "INT4", "INT8", "SERIAL", "BIGSERIAL", "SMALLSERIAL":
		return "integer"
	case "DECIMAL", "NUMERIC":
		return "decimal"
	case "CHAR", "BPCHAR", "VARCHAR", "TEXT", "TINYTEXT", "MEDIUMTEXT", "LONGTEXT", "CHARACTER", "CHARACTER VARYING", "CHARACTER LARGE OBJECT", "CLOB":
		return "text"
	case "BINARY", "VARBINARY", "BYTEA", "BLOB", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB", "BINARY VARYING", "BINARY LARGE OBJECT":
		return "bytes"
	case "UUID":
		return "uuid"
	case "BOOLEAN", "BOOL":
		return "bool"
	case "BIT":
		if engine == "mysql" {
			return "bit"
		}
	case "TIMESTAMPTZ":
		return "utc"
	case "TIMESTAMP":
		if engine == "mysql" {
			return "epoch"
		}
		return "temporal"
	case "DATE", "TIME", "DATETIME", "TIMESTAMP WITHOUT TIME ZONE", "TIME WITHOUT TIME ZONE":
		return "temporal"
	case "JSON", "JSONB":
		if engine != "h2" {
			return "json"
		}
	}
	return ""
}

var rowUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)

func validRowNumber(s string, integer bool) bool {
	s = strings.TrimPrefix(s, "-")
	left, right, fractional := strings.Cut(s, ".")
	if left == "" || fractional && (integer || right == "") {
		return false
	}
	for _, part := range []string{left, right} {
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}
	return true
}

// Integer and decimal keys stay numeric, allowing an index-ordered scan.
// Character keys use the same byte ordering on both servers and in Go.
func (p *comparePlan) bytes(expr string) string {
	switch p.engine {
	case "mysql":
		return "CAST(CONVERT(" + expr + " USING utf8mb4) AS BINARY)"
	case "postgresql":
		return "pg_catalog.convert_to(CAST(" + expr + " AS text), 'UTF8')"
	default:
		return "STRINGTOUTF8(" + expr + ")"
	}
}

// PostgreSQL bpchar is blank-padded when read through JDBC, while its
// conversion to text removes the padding. Use one representation in the
// stream, byte sort, filters and optimistic predicates. Older Agents may
// report the native spelling, newer ones normalize it to JDBC CHAR.
func postgresPaddedChar(engine, name string) bool {
	if engine != "postgresql" {
		return false
	}
	switch strings.ToUpper(name) {
	case "BPCHAR", "CHAR", "CHARACTER":
		return true
	}
	return false
}

func (p *comparePlan) projection(f compareField) string {
	q := f.quoted
	switch f.kind {
	case "text":
		if postgresPaddedChar(p.engine, f.Type) {
			return "CAST(" + q + " AS text)"
		}
	case "bytes":
		switch p.engine {
		case "postgresql":
			return "pg_catalog.encode(" + q + ", 'hex')"
		case "mysql":
			return "HEX(" + q + ")"
		default:
			return "RAWTOHEX(" + q + ")"
		}
	case "bit":
		return "CAST(" + q + " AS UNSIGNED)"
	case "utc":
		return "CAST((" + q + " AT TIME ZONE 'UTC') AS text)"
	case "epoch":
		return "CAST(UNIX_TIMESTAMP(" + q + ") AS CHAR)"
	case "temporal":
		if p.engine == "mysql" {
			return "CAST(" + q + " AS CHAR)"
		}
	case "json":
		if p.engine == "postgresql" {
			return "CAST(" + q + " AS text)"
		}
		return "CONVERT(" + q + " USING utf8mb4)"
	}
	return q
}

func (p *comparePlan) selectSQL(side int) string {
	cols := make([]string, len(p.fields))
	for i, f := range p.fields {
		cols[i] = p.projection(f)
		if cols[i] != f.quoted {
			cols[i] += " AS " + f.quoted
		}
	}
	order := make([]string, len(p.keys))
	for i, k := range p.keys {
		f := p.fields[k]
		order[i] = f.quoted
		if f.kind == "text" {
			order[i] = p.bytes(f.quoted)
		}
	}
	// One extra row detects an incomplete range even at an exact page edge.
	return "SELECT " + strings.Join(cols, ", ") + " FROM " + p.names[side] + p.where + " ORDER BY " + strings.Join(order, ", ") + " LIMIT " + strconv.Itoa(p.limit+1)
}
