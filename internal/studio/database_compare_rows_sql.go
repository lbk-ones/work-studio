package studio

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

var rowEscapePG = strings.NewReplacer("\\", "\\\\", "'", "''", "\n", "\\n", "\r", "\\r", "\t", "\\t")

func (p *comparePlan) textValue(v string) (string, error) {
	if !utf8.ValidString(v) {
		return "", errors.New("发现无效 UTF-8 数据，仅提供差异")
	}
	switch p.engine {
	case "mysql":
		// A backslash can change the next quote's meaning depending on
		// NO_BACKSLASH_ESCAPES. Avoid depending on either interpretation.
		if strings.ContainsRune(v, '\\') || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return "CONVERT(X'" + hex.EncodeToString([]byte(v)) + "' USING utf8mb4)", nil
		}
	case "postgresql":
		if strings.ContainsRune(v, 0) {
			return "", errors.New("PostgreSQL 文本含 NUL，仅提供差异")
		}
		return "E'" + rowEscapePG.Replace(v) + "'", nil
	case "h2":
		if strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return "UTF8TOSTRING(X'" + hex.EncodeToString([]byte(v)) + "')", nil
		}
	}
	return "'" + strings.ReplaceAll(v, "'", "''") + "'", nil
}

func (p *comparePlan) literal(f compareField, cell *string) (string, error) {
	if cell == nil {
		if !f.Nullable {
			return "", fmt.Errorf("目标字段 %q 不允许 NULL，仅提供差异", f.Name)
		}
		return "NULL", nil
	}
	v := *cell
	switch f.kind {
	case "decimal", "integer", "bit":
		if validRowNumber(v, f.kind != "decimal") && !(p.engine == "mysql" && f.AutoIncrement && v == "0") {
			return v, nil
		}
	case "epoch":
		if validRowNumber(v, false) && compareRowNumbers(v, "0") > 0 {
			return "FROM_UNIXTIME(" + v + ")", nil
		}
	case "utc":
		if v != "infinity" && v != "-infinity" {
			v += "+00"
		}
		literal, err := p.textValue(v)
		if err != nil {
			return "", err
		}
		return "CAST(" + literal + " AS timestamptz)", nil
	case "bool":
		switch strings.ToLower(v) {
		case "1", "t", "true":
			return "TRUE", nil
		case "0", "f", "false":
			return "FALSE", nil
		}
	case "bytes":
		if _, err := hex.DecodeString(v); err == nil {
			if p.engine == "postgresql" {
				return "pg_catalog.decode('" + v + "', 'hex')", nil
			}
			return "X'" + v + "'", nil
		}
	case "uuid":
		if rowUUID.MatchString(v) {
			return "CAST('" + v + "' AS UUID)", nil
		}
	case "text", "json", "temporal":
		return p.textValue(v)
	}
	return "", fmt.Errorf("字段 %q 含无法安全还原的值，仅提供差异", f.Name)
}

// FROM_UNIXTIME returns a local DATETIME. During a fall-back hour two
// instants can have the same local wall time. Check both old and new
// instants in the actual execution session, without changing its time zone.
// Call only after literal has validated the epoch as a positive decimal.
func compareEpochGuard(literal, epoch string) string {
	return "UNIX_TIMESTAMP(" + literal + ") = " + epoch
}

// Include every original target field in the optimistic check. Native key
// equality permits index lookup; the byte predicate prevents a collation from
// accepting case changes, padding or accent differences as untouched text.
func (p *comparePlan) original(f compareField, cell *string) (string, error) {
	q := f.quoted
	if cell == nil {
		return q + " IS NULL", nil
	}
	value, err := p.literal(f, cell)
	if err != nil {
		return "", err
	}
	switch f.kind {
	case "text", "json":
		expr := q
		if f.kind == "json" {
			expr = p.projection(f)
		}
		check := p.bytes(expr) + " = " + p.bytes(value)
		if f.key {
			check = q + " = " + value + " AND " + check
		}
		return check, nil
	case "epoch":
		return "UNIX_TIMESTAMP(" + q + ") = " + *cell + " AND " + compareEpochGuard(value, *cell), nil
	}
	return q + " = " + value, nil
}

func (p *comparePlan) insert(row []*string) (string, error) {
	cols, values := make([]string, len(row)), make([]string, len(row))
	var checks []string
	for i, f := range p.fields {
		lit, err := p.literal(f, row[i])
		if err != nil {
			return "", err
		}
		cols[i], values[i] = f.quoted, lit
		if f.kind == "epoch" && row[i] != nil {
			checks = append(checks, compareEpochGuard(lit, *row[i]))
		}
	}
	// The top-level LEFT JOIN also works on MySQL when reading the same
	// table as the INSERT target. A matching key outside the filter still
	// blocks insertion. Duplicate-key errors are never ignored or replaced.
	on := make([]string, len(p.keys))
	for i, k := range p.keys {
		on[i] = "ws_old." + cols[k] + " = " + values[k]
	}
	checks = append(checks, "ws_old."+cols[p.keys[0]]+" IS NULL")
	return "INSERT INTO " + p.names[1] + " (" + strings.Join(cols, ", ") + ") SELECT " + strings.Join(values, ", ") +
		" FROM (SELECT 1 AS ws_one) AS ws_seed LEFT JOIN " + p.names[1] + " AS ws_old ON " +
		strings.Join(on, " AND ") + " WHERE " + strings.Join(checks, " AND ") + ";\n", nil
}

func (p *comparePlan) statement(source, target []*string) (string, error) {
	if target == nil {
		return p.insert(source)
	}
	where := make([]string, len(target))
	var set []string
	for i, f := range p.fields {
		guard, err := p.original(f, target[i])
		if err != nil {
			return "", err
		}
		where[i] = guard
		if source == nil || f.key {
			continue
		}
		if f.equal(source[i], target[i]) {
			// Explicitly preserve a MySQL TIMESTAMP/DATETIME with ON UPDATE.
			if p.engine == "mysql" && (f.kind == "epoch" || f.kind == "temporal") {
				set = append(set, f.quoted+" = "+f.quoted)
			}
			continue
		}
		if f.PrimaryKey || f.AutoIncrement {
			return "", fmt.Errorf("同键记录的目标主键或标识列 %q 不一致，仅提供差异", f.Name)
		}
		value, err := p.literal(f, source[i])
		if err != nil {
			return "", err
		}
		if f.kind == "epoch" && source[i] != nil {
			where = append(where, compareEpochGuard(value, *source[i]))
		}
		set = append(set, f.quoted+" = "+value)
	}
	suffix := " WHERE " + strings.Join(where, " AND ") + ";\n"
	if source == nil {
		return "DELETE FROM " + p.names[1] + suffix, nil
	}
	if len(set) == 0 {
		return "", errors.New("没有可写的差异字段，仅提供差异")
	}
	return "UPDATE " + p.names[1] + " SET " + strings.Join(set, ", ") + suffix, nil
}
